// #482: a session's running shells that are not on screen are reached from its own pane: the header says "Shells N" in place of
// "+ Shell", one press shows them again, the arrow beside it lists them, and the palette finds them by their sidebar name.
// Runs on insertpage.js's page (the real tabs.js, shelldock.js, shellnest.js) with the REAL renderBar put back, so the header
// under test is the one the user presses, and with revealShell and the menu functions cut out of app.js.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { page } = require("./insertpage.js");
const { Text } = require("./fakedom.js");
const { headerShells } = require("../static/shellnest.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
function fnSource(file, name) {
  const text = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(text);
  assert.ok(m, name + " is a top-level function of " + file);
  return text.slice(m.index, text.indexOf("\n}\n", m.index) + 2);
}
function methodSource(name) {
  const text = read("tabs.js");
  const at = text.indexOf("\n  " + name + "() {\n");
  assert.ok(at > 0, name + " is a method of Cell");
  return "Cell.prototype." + name + " = function " + text.slice(at + 3, text.indexOf("\n  }\n", at) + 4) + ";";
}

function storage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}
const row = (id, over) => Object.assign({ id, name: "sh:culibox", activity: "idle", need: "", status: "running", runtime: "box" }, over);
const ROWS = () => [
  row("api", { name: "api" }), row("web", { name: "web" }),
  row("s1", { parent_id: "api", created: "2026-12-01T00:00:01Z" }), row("s2", { parent_id: "api", created: "2026-12-01T00:00:02Z" }),
];

// A desktop page with the real header, booted on `rows`.
function world(opts) {
  opts = opts || {};
  const p = page({ localStorage: opts.ls || storage(), setTimeout: () => 1, clearTimeout() {} }, { before: ["layout.js"] });
  const spawned = [];
  // The header appends words beside a glyph: a string becomes a text node, as in a DOM.
  p.DNode.prototype.append = function (...cs) { for (const c of cs) this.appendChild(typeof c === "string" ? new Text(c) : c); };
  Object.assign(p.ctx, {
    boxRuntime: "runc", IS_MAC: false, spawnShellIn: (cell, side, trigger) => { spawned.push([side, !!trigger]); },
    acctBadgeEl: () => null, awsBadgeEl: () => null, paintDrawerTabs() {}, runSessionAction() {}, seenCanMark: () => false, ssoDoneShown: () => false,
    $: (id) => p.doc.getElementById(id), syncRowMenuExpanded() {}, menuPlace: () => ({ left: 0, top: 0 }), MENU_GAP: 4, ROW_MENU_GAP: 5,
    sessionMenuSid: null, sessionMenuAnchor: null, sessionMenuRowSid: null,
  });
  const uiIcon = p.ctx.uiIcon;
  p.ctx.uiIcon = (name, o) => { const n = uiIcon(); n.setAttribute("data-icon", name); if (o && o.cls) n.setAttribute("class", o.cls); return n; };
  for (const f of ["tier.js", "fsops.js", "spawnpreview.js", "claudemark.js", "attention.js", "activity.js", "usage.js", "analytics.js", "shortcuts.js", "deskshell.js", "elevation.js", "sessionrow.js", "kitmenu.js"]) p.run(read(f));
  for (const n of ["renderBar", "renderHeader"]) p.run(methodSource(n));
  p.ctx.svMenuRow = () => null; // savedmenu.test.js's
  for (const n of ["revealShell", "closeSessionMenu", "openSessionMenu", "placeSessionMenu", "toggleSessionMenuAt", "kitMenuNodes"]) p.run(fnSource("app.js", n));
  p.run("Cell.prototype._renderDockBar = function () {};"); // the dock's own bar is not under test
  const menu = new p.DNode("div");
  menu.querySelector = () => menu.children.find((n) => n.className === "menu-item") || null; // ".menu-item, .mi"
  menu.id = "session-menu"; p.els["session-menu"] = menu; p.doc.body.appendChild(menu);
  p.ctx.lastSessions = opts.rows || ROWS();
  p.run("cap = " + (opts.cap || 1) + "; shellDocksRestore(lastSessions); restoreLayout(lastSessions);");
  if (opts.width) p.width(opts.width);
  const q = JSON.stringify;
  const ev = () => ({ stopPropagation() {}, preventDefault() {} });
  const w = {
    p, menu, spawned, run: p.run,
    open: (id, o) => p.run("openTerminal(" + q(id) + "," + q(id) + (o ? "," + q(o) : "") + ")"),
    cell: () => p.run("focusedCell"),
    find: (cls, c) => (c || w.cell()).bar.querySelector("." + cls),
    // What the shell control of the header reads, "" for none.
    says: (c) => { const b = w.find("ph-shell", c); return b && !b.hidden ? b.textContent.trim() : ""; },
    press: (n) => n.onclick(ev()),
    // One poll with these rows, as refreshSessions drives it.
    poll: (rows) => { if (rows) p.ctx.lastSessions = rows; for (const c of p.run("cells").slice()) c.repaintReply(); },
    docked: () => { const c = w.cell(), sh = c._shownShell(), d = c.dock; return JSON.parse(JSON.stringify({ main: c.activeTab.id, shell: sh ? sh.id : null, side: d && d.placement, ratio: d && d.ratio, ids: d ? d.ids : [] })); },
    items: () => menu.children.map((n) => (n.className === "menu-sep" ? "--" : n.children.slice(1).map((c) => c.textContent).join(" | "))),
    item: (label) => menu.children.find((n) => n.children[1] && n.children[1].textContent === label),
    isOpen: () => menu.classList.contains("open"),
  };
  return w;
}

// Nodes, tabs and panes are compared with ok(a === b): a failing strictEqual would print the whole page.

// ---- the decision, pure ----

test("headerShells: no shell, all on screen, some hidden; ended and stopped shells do not count", () => {
  const rows = ROWS();
  const at = (map) => (id) => map[id] || "hidden";
  assert.deepStrictEqual(headerShells("web", rows, at({})), { shells: [], off: [] });
  assert.deepStrictEqual(headerShells(null, rows, at({})), { shells: [], off: [] });
  assert.deepStrictEqual(headerShells("api", rows, at({ s1: "on screen", s2: "on screen" })).off, []);
  assert.deepStrictEqual(headerShells("api", rows, at({ s1: "on screen" })), {
    shells: [{ id: "s1", label: "shell 1", place: "on screen" }, { id: "s2", label: "shell 2", place: "hidden" }], off: ["s2"],
  });
  for (const gone of [{ exited: true }, { status: "exited" }, { stopped: true }]) {
    const r = headerShells("api", rows.map((s) => (s.id === "s1" ? { ...s, ...gone } : s)), at({}));
    assert.deepStrictEqual(r.shells.map((x) => x.label), ["shell 2"], JSON.stringify(gone) + ": the other keeps its sidebar number");
  }
});

// ---- the header ----

test("a session with no shell keeps + Shell, one press starts one, and there is no arrow", () => {
  const w = world();
  w.open("web");
  assert.strictEqual(w.says(), "+ Shell");
  assert.ok(w.find("ph-sh-more") === null);
  w.press(w.find("ph-shell"));
  assert.deepStrictEqual(w.spawned, [["dock", true]]);
});

test("shells on screen: the header is + Shell as before; Hide turns it into Shells 2, one press shows them where they were", () => {
  const w = world();
  w.open("api");
  assert.strictEqual(w.says(), "+ Shell", "the dock's strip lists them");
  w.cell().setDockPlacement("right");
  w.cell().setDockRatio(0.6);
  w.cell().activateShell("s2");
  const was = w.docked();
  const tab = w.run('terminalTabFor("s1")');
  w.cell().hideDock();
  assert.strictEqual(w.says(), "Shells2", "at once, not at the next poll");
  const b = w.find("ph-shell");
  assert.match(b.getAttribute("aria-label"), /^Shells 2/);
  w.press(b);
  assert.deepStrictEqual(w.docked(), was, "side, size and active shell");
  assert.strictEqual(w.run("focusedTerminal()").id, "s2", "with the keyboard");
  assert.ok(w.run('terminalTabFor("s1")') === tab, "the same attached tab");
  assert.strictEqual(w.says(), "+ Shell");
  assert.deepStrictEqual(w.spawned, [], "nothing was started");
});

test("a shell closed from the dock: Shells 2 while the other is still docked; one press docks it again", () => {
  const w = world();
  w.open("api");
  w.cell().removeShell("s2", true);
  assert.strictEqual(w.says(), "Shells2");
  assert.deepStrictEqual(w.docked().ids, ["s1"]);
  w.press(w.find("ph-shell"));
  assert.deepStrictEqual(w.docked(), { main: "api", shell: "s2", side: "below", ratio: 0.4, ids: ["s1", "s2"] });
  assert.strictEqual(w.says(), "+ Shell");
});

test("every shell closed from the dock comes back at the kept side, each attached once", () => {
  const w = world();
  w.open("api");
  w.cell().setDockPlacement("right");
  w.cell().removeShell("s1", true);
  w.cell().removeShell("s2", true);
  assert.strictEqual(w.says(), "Shells2");
  w.press(w.find("ph-shell"));
  assert.deepStrictEqual(w.docked().ids.slice().sort(), ["s1", "s2"]);
  assert.strictEqual(w.docked().side, "right");
  assert.strictEqual(w.cell().dockTabs.size, 2);
  assert.strictEqual(w.cell().tabs.length, 1);
});

test("a shell in its own pane on screen is on screen; closing that pane's tab makes it Shells N", () => {
  const w = world({ cap: 2 });
  w.open("api");
  const api = w.cell();
  w.open("s2", { newPane: true });
  w.poll();
  assert.strictEqual(w.says(api), "+ Shell");
  w.run("cells[1].closeTab(cells[1].tabs[0])");
  w.poll();
  assert.strictEqual(w.says(api), "Shells2");
});

test("the agent's half maximized: its shells are not on screen, so Shells 2, and one press shows both halves", () => {
  const w = world();
  w.open("api");
  w.run('toggleHalf(focusedCell, "agent")');
  assert.strictEqual(w.says(), "Shells2");
  w.press(w.find("ph-shell"));
  assert.strictEqual(w.run("halfOf(focusedCell)"), null);
  assert.strictEqual(w.docked().shell, "s1");
  assert.strictEqual(w.says(), "+ Shell");
});

test("a pane maximized as a whole stays maximized while its hidden shells come back", () => {
  const w = world({ cap: 2 });
  w.open("api"); w.open("web"); w.open("api");
  w.cell().hideDock();
  w.run("toggleMax(focusedCell)");
  assert.strictEqual(w.says(), "Shells2");
  w.press(w.find("ph-shell"));
  assert.strictEqual(w.run("maximized === focusedCell"), true);
  assert.strictEqual(w.docked().shell, "s1");
});

test("maximized, with a shell in a pane of its own behind it: one press brings it beside the agent, the same tab", () => {
  const w = world({ cap: 2, rows: ROWS().filter((s) => s.id !== "s2") });
  w.open("api");
  w.open("s1", { newPane: true });
  const tab = w.run('terminalTabFor("s1")');
  w.run("toggleMax(cells[0])");
  assert.strictEqual(w.says(), "Shells1");
  w.press(w.find("ph-shell"));
  assert.deepStrictEqual(w.docked(), { main: "api", shell: "s1", side: "below", ratio: 0.4, ids: ["s1"] });
  assert.ok(w.run('terminalTabFor("s1")') === tab);
  assert.strictEqual(tab.disposed, false);
});

test("a file tab in front of the agent hides its dock: Shells 2, and one press brings the agent and its shells to the front", () => {
  const w = world();
  w.open("api");
  w.cell().addTab(w.p.viewer("/w/README.md"));
  assert.strictEqual(w.says(), "Shells2");
  w.press(w.find("ph-shell"));
  assert.strictEqual(w.docked().main, "api");
  assert.strictEqual(w.docked().shell, "s1");
  assert.strictEqual(w.says(), "+ Shell");
});

// ---- repaint ----

test("a poll that changes nothing leaves the header's nodes; one that changes the count repaints it and keeps focus", () => {
  const w = world();
  w.open("api");
  w.cell().hideDock();
  const words = w.find("ph-shell"), arrow = w.find("ph-sh-more"), more = w.find("ph-more");
  w.poll();
  assert.ok(w.find("ph-more") === more, "not rebuilt");
  arrow.focus();
  w.p.doc.activeElement = arrow;
  w.poll(ROWS().concat(row("s3", { parent_id: "api", created: "2026-12-01T00:00:03Z" })));
  assert.strictEqual(w.says(), "Shells3");
  assert.ok(w.find("ph-shell") === words, "the same buttons, so an open menu can hand focus back");
  assert.ok(w.find("ph-sh-more") === arrow);
  assert.ok(w.p.doc.activeElement === arrow);
  w.poll(ROWS().filter((s) => s.parent_id !== "api"));
  assert.strictEqual(w.says(), "+ Shell", "the last one ended");
});

test("while a new shell starts in this pane, a poll that already lists it does not flash Shells N", () => {
  const w = world();
  w.open("web");
  w.p.ctx.shellSpawning = new Set([w.cell()]);
  w.poll(ROWS().concat(row("n", { parent_id: "web" })));
  assert.strictEqual(w.says(), "+ Shell");
  w.p.ctx.shellSpawning.clear();
  w.poll();
  assert.strictEqual(w.says(), "Shells1");
});

// ---- the arrow's menu ----

test("the arrow lists the shells, Show both, and New shell with its shortcut", () => {
  const w = world();
  w.open("api");
  w.cell().hideDock();
  const a = w.find("ph-sh-more");
  assert.strictEqual(a.getAttribute("aria-haspopup"), "menu");
  assert.strictEqual(a.getAttribute("aria-expanded"), "false");
  assert.ok(a.getAttribute("aria-label"));
  w.press(a);
  assert.deepStrictEqual(w.items(), ["shell 1 | hidden", "shell 2 | hidden", "--", "Show both beside the agent", "New shell | Ctrl+Shift+`"]);
  assert.strictEqual(w.item("shell 1").getAttribute("aria-label"), "shell 1, hidden");
  assert.strictEqual(a.getAttribute("aria-expanded"), "true");
  assert.ok(w.p.doc.activeElement === w.item("shell 1"), "the first row has the keyboard");
  w.run("closeSessionMenu(true)"); // Escape
  assert.strictEqual(a.getAttribute("aria-expanded"), "false");
  assert.ok(w.p.doc.activeElement === a);
  w.press(a); w.press(a);
  assert.strictEqual(w.isOpen(), false, "a second press closes it");
});

test("a menu row shows that shell; New shell starts one; the menu closes first", () => {
  const w = world();
  w.open("api");
  w.cell().hideDock();
  w.press(w.find("ph-sh-more"));
  w.press(w.item("shell 2"));
  assert.strictEqual(w.isOpen(), false);
  assert.strictEqual(w.docked().shell, "s2");
  w.cell().hideDock();
  w.press(w.find("ph-sh-more"));
  w.press(w.item("New shell"));
  assert.deepStrictEqual(w.spawned, [["dock", false]]);
});

test("three shells: Show all 3 beside the agent; one shell: no such row; no shell template: no New shell", () => {
  const w = world({ rows: ROWS().concat(row("s3", { parent_id: "api", created: "2026-12-01T00:00:03Z" })) });
  w.open("api");
  w.cell().hideDock();
  w.press(w.find("ph-sh-more"));
  assert.ok(w.item("Show all 3 beside the agent"));
  const one = world({ rows: ROWS().filter((s) => s.id !== "s2") });
  one.p.ctx.window.shellProfile = "";
  one.open("api");
  one.cell().hideDock();
  assert.strictEqual(one.says(), "Shells1", "the way back does not need a shell template");
  one.press(one.find("ph-sh-more"));
  assert.deepStrictEqual(one.items(), ["shell 1 | hidden"]);
});

test("Show both beside the agent also brings back a shell from its own pane", () => {
  const w = world({ cap: 2 });
  w.open("api");
  const api = w.cell();
  w.open("s2", { newPane: true });
  api.hideDock();
  w.press(w.find("ph-sh-more", api));
  assert.deepStrictEqual(w.items().slice(0, 2), ["shell 1 | hidden", "shell 2 | own pane"]);
  w.press(w.item("Show both beside the agent"));
  assert.ok(w.cell() === api);
  assert.deepStrictEqual(w.docked().ids, ["s1", "s2"]);
  assert.strictEqual(w.run("cells.length"), 1);
});

test("the words' press leaves a shell in its own pane on screen where it is", () => {
  const w = world({ cap: 2 });
  w.open("api");
  const api = w.cell();
  w.open("s2", { newPane: true });
  api.hideDock();
  w.press(w.find("ph-shell", api));
  assert.deepStrictEqual(w.docked().ids, ["s1"]);
  assert.strictEqual(w.run("cells.length"), 2);
});

// ---- narrow, and the phone ----

test("narrow: the arrow's rows are in the ⋯ menu, under the pane's own; + Shell on screen adds none", () => {
  const w = world();
  w.open("api");
  const c = w.cell();
  c._narrow = true;
  c.hideDock();
  assert.strictEqual(w.says(), "Shells2");
  assert.ok(w.find("ph-sh-more") === null);
  w.press(w.find("ph-more"));
  assert.deepStrictEqual(w.items().slice(0, 8), ["Maximize pane", "Close pane (the session keeps running)", "--",
    "shell 1 | hidden", "shell 2 | hidden", "--", "Show both beside the agent", "New shell | Ctrl+Shift+`"]);
  w.press(w.item("Show both beside the agent"));
  assert.strictEqual(w.docked().shell, "s1");
  w.press(w.find("ph-more"));
  assert.ok(!w.item("shell 1") && !w.item("New shell"), "today's menu");
});

test("the phone's bar is untouched: +sh, no Shells control", () => {
  const w = world({ width: 390 });
  w.open("api");
  w.poll();
  assert.ok(w.find("ph-shell") === null);
  assert.ok(w.find("ph-sh-more") === null);
  assert.ok(w.find("cell-sh"));
});

test("Ctrl+Shift+backtick always starts a new shell, also over a hidden dock", () => {
  const app = read("app.js");
  const at = app.indexOf('bindShortcut("shell.below"');
  assert.match(app.slice(at, app.indexOf("\n});\n", at)), /spawnShellIn\(focusedCell, "dock"\);\n  return true;/);
});
