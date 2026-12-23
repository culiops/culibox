"use strict";
// UI simplify slice E, Library (desktop): empty Skills / Plugins / Program folders share one line with Add, one Add menu in the
// head, the From column goes when every row is from CuliBox, and the Tools table shows three rows then "N more", never hiding
// a tool that is installed, installing, failed, removable, updatable, in use or saying something.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text, EvNode } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function page({ desktop = true, view } = {}) {
  const doc = { activeElement: null, listeners: {} };
  doc.createElement = (t) => new EvNode(t, doc);
  doc.createElementNS = (_ns, t) => new EvNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (t, f) => { (doc.listeners[t] = doc.listeners[t] || []).push(f); };
  const byId = {};
  for (const id of ["library-body", "library-err"]) { const n = doc.createElement("div"); n.id = id; byId[id] = n; }
  doc.getElementById = (id) => byId[id] || null;
  const box = Object.assign({
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON, Date, setTimeout: () => 0, clearTimeout: () => {},
    ran: [], drawerDesktop: () => desktop, api: async () => view,
    pendingRegion: () => () => {}, askDialog: async () => ({ outcome: "cancel", value: "" }), withPending: (_el, _l, fn) => fn(),
  }, iconStubs(() => new Node("svg", doc)));
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["kitmenu.js", "accessmodel.js", "libraryupdates.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  const lex = (code) => vm.runInContext(code, ctx);
  box.libpAddStart = () => box.ran.push("somewhere");
  box.libhAddStart = () => box.ran.push("machine");
  return { box, doc, lex, body: byId["library-body"], paint: (v) => box.renderLibrary(v) };
}

const ship = (name, kind, extra) => Object.assign({ name, kind, origin: "shipped", description: name + " d", source: { type: "image" }, version: { label: "1" }, scripts: 0, on_in: [] }, extra);
const tool = (name, t, entry) => ship(name, "tool", Object.assign({ tool: Object.assign({ state: "not_installed", version: "1" }, t) }, entry));
const MCP = ship("grafana", "mcp");
const VIEW = (entries, extra) => Object.assign({ entries, updates: { on: true }, from_host: true }, extra);

const sections = (p) => p.body.children.map((s) => s.getAttribute("data-group"));
const section = (p, g) => p.body.children.find((s) => s.getAttribute("data-group") === g);
const headers = (sec) => sec.querySelectorAll("th").map((t) => t.own);
const names = (sec) => sec.querySelectorAll("tbody.crow").filter((tb) => !tb.hidden).map((tb) => tb.getAttribute("data-tool"));
const hiddenNames = (sec) => sec.querySelectorAll("tbody.crow").filter((tb) => tb.hidden).map((tb) => tb.getAttribute("data-tool"));
const moreBtn = (sec) => sec.querySelector("button.lib-more-t");

test("Skills, Plugins and Program folders with nothing share one line with Add, after the tables; only the empty ones are named", () => {
  const p = page();
  p.paint(VIEW([MCP, tool("a", {})]));
  assert.deepStrictEqual(sections(p), ["mcp", "tools", "none"]);
  const line = section(p, "none");
  assert.strictEqual(line.querySelector("b").textContent, "Skills, plugins and program folders");
  assert.match(line.textContent, /None added yet\./);
  assert.strictEqual(line.querySelectorAll("table").length, 0);
  p.paint(VIEW([MCP, ship("s", "skill"), tool("a", {})]));
  assert.deepStrictEqual(sections(p), ["mcp", "skills", "tools", "none"]);
  assert.strictEqual(section(p, "none").querySelector("b").textContent, "Plugins and program folders");
  p.paint(VIEW([MCP, ship("s", "skill"), ship("g", "plugin"), tool("a", {})]));
  assert.strictEqual(section(p, "none").querySelector("b").textContent, "Program folders");
});

test("the line's Add offers both ways in a menu, or goes straight to the one there is", () => {
  const p = page();
  p.paint(VIEW([MCP]));
  const line = section(p, "none");
  const btn = line.querySelector("button.lib-none-add");
  assert.strictEqual(btn.getAttribute("aria-haspopup"), "menu");
  const menu = line.querySelector("div.menu");
  assert.strictEqual(menu.hidden, true);
  btn.onclick();
  assert.strictEqual(menu.hidden, false);
  const items = menu.querySelectorAll("button.menu-item");
  assert.deepStrictEqual(items.map((b) => b.textContent), ["Add from somewhere else\u2026", "Add from this machine\u2026"]);
  assert.strictEqual(p.doc.activeElement, items[0]);
  items[1].onclick();
  assert.deepStrictEqual(Array.from(p.box.ran), ["machine"]);
  assert.strictEqual(menu.hidden, true);
  assert.strictEqual(p.doc.activeElement, btn);
  p.paint(VIEW([MCP], { from_host: false }));
  const only = section(p, "none").querySelector("button.lib-none-add");
  assert.strictEqual(only.getAttribute("aria-haspopup"), null);
  only.onclick();
  assert.deepStrictEqual(Array.from(p.box.ran), ["machine", "somewhere"]);
});

test("the updates-off line is not lost when Skills is one of the empty kinds", () => {
  const p = page();
  p.paint(VIEW([MCP], { updates: { on: false } }));
  assert.match(section(p, "none").textContent, /Updates are not checked/);
});

test("From goes when every row is from CuliBox, and the head says it once", () => {
  const p = page();
  p.paint(VIEW([MCP, ship("s", "skill"), tool("a", {})]));
  for (const g of ["mcp", "skills", "tools"]) {
    const sec = section(p, g);
    assert.deepStrictEqual(headers(sec), ["Name", "Version", "On in", ""], g);
    assert.strictEqual(sec.querySelector("colgroup").children.length, 4);
    assert.strictEqual(sec.textContent.split("CuliBox, updated with it").length, 2, g);
    assert.doesNotMatch(sec.textContent, /are updated with CuliBox/, g + ": said once");
    assert.strictEqual(sec.querySelector("tbody.crow").querySelector("tr").children.length, 4);
  }
});

test("From stays where one row was added by you", () => {
  const p = page();
  const added = { name: "kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://x.example.com/mcp", host: "x.example.com" }, version: {}, scripts: 0, on_in: [] };
  p.paint(VIEW([MCP, added]));
  assert.deepStrictEqual(headers(section(p, "mcp")), ["Name", "From", "Version", "On in", ""]);
  assert.match(section(p, "mcp").textContent, /Servers from CuliBox are updated with CuliBox\./);
});

test("Tools: three rows, then N more, whose number is the rows it hides, closed, none installed", () => {
  const p = page();
  p.paint(VIEW([MCP, ...["a", "b", "c", "d", "e", "f"].map((n) => tool(n, {}))]));
  const sec = section(p, "tools");
  assert.deepStrictEqual(names(sec), ["a", "b", "c"]);
  assert.deepStrictEqual(hiddenNames(sec), ["d", "e", "f"]);
  const b = moreBtn(sec);
  assert.strictEqual(b.textContent, "\u203a3 more");
  assert.strictEqual(b.getAttribute("aria-expanded"), "false");
  assert.match(sec.querySelector("tbody.lib-more").textContent, /none installed/);
  assert.strictEqual(sec.querySelector("tbody.lib-more").querySelector("td").getAttribute("colspan"), "4");
  b.onclick();
  assert.strictEqual(b.getAttribute("aria-expanded"), "true");
  assert.deepStrictEqual(hiddenNames(sec), []);
});

test("Tools: a single row is not folded", () => {
  const p = page();
  p.paint(VIEW([MCP, ...["a", "b", "c", "d"].map((n) => tool(n, {}))]));
  assert.deepStrictEqual(names(section(p, "tools")), ["a", "b", "c", "d"]);
  assert.strictEqual(moreBtn(section(p, "tools")), null);
});

test("Tools: what matters is never behind N more", () => {
  const p = page();
  const special = [
    tool("installed", { state: "ready", installed: "1" }),
    tool("installing", { state: "installing" }),
    tool("failed", { state: "failed", failed_text: "boom" }),
    tool("unknown", { state: "unknown" }),
    tool("noarch", { state: "no_arch" }),
    tool("older", { state: "ready", installed: "0", version: "1" }),
    tool("on", {}, { on_in: ["p"] }),
    tool("everybox", {}, { every_box: true }),
    tool("notice", { notice: "no_signin" }),
    tool("mine", {}, { origin: "added", source: { type: "download" } }),
  ];
  p.paint(VIEW([MCP, tool("p1", {}), tool("p2", {}), ...special]));
  const sec = section(p, "tools");
  assert.deepStrictEqual(hiddenNames(sec), ["p1", "p2"]);
  assert.deepStrictEqual(names(sec), special.map((t) => t.name));
});

test("Tools: pinned rows count toward the three", () => {
  const p = page();
  p.paint(VIEW([MCP, tool("a", {}), tool("b", {}), tool("c", {}), tool("d", {}), tool("z", { state: "ready", installed: "1" })]));
  assert.deepStrictEqual(names(section(p, "tools")), ["a", "b", "z"]);
  assert.match(moreBtn(section(p, "tools")).textContent, /2 more/);
});

test("Tools: the open fold and focus survive a repaint", () => {
  const p = page();
  const v = () => VIEW([MCP, ...["a", "b", "c", "d", "e"].map((n) => tool(n, {}))]);
  p.paint(v());
  moreBtn(section(p, "tools")).onclick();
  moreBtn(section(p, "tools")).focus();
  p.paint(v());
  const b = moreBtn(section(p, "tools"));
  assert.strictEqual(b.getAttribute("aria-expanded"), "true");
  assert.strictEqual(p.doc.activeElement, b);
  assert.strictEqual(b.focusOpts.preventScroll, true);
  const inst = section(p, "tools").querySelectorAll("button").find((x) => x.getAttribute("aria-label") === "Install d");
  inst.focus();
  p.paint(v());
  assert.strictEqual(p.doc.activeElement.getAttribute("aria-label"), "Install d");
  assert.notStrictEqual(p.doc.activeElement, inst);
});

test("Tools: a poll redraw keeps focus on the fold's button", async () => {
  const base = ["a", "b", "c", "d", "e"].map((n) => tool(n, {}));
  let v = VIEW([MCP, ...base]);
  const p = page();
  p.box.api = async () => v;
  p.paint(v);
  moreBtn(section(p, "tools")).focus();
  v = VIEW([MCP, tool("a", { state: "installing" }), ...base.slice(1)]);
  await p.lex("libtRefresh")();
  assert.strictEqual(p.doc.activeElement, moreBtn(section(p, "tools")));
});

test("at 700px and below the page is as before: five columns, every kind's table, every tool", () => {
  const p = page({ desktop: false });
  p.paint(VIEW([MCP, ...["a", "b", "c", "d", "e"].map((n) => tool(n, {}))]));
  assert.deepStrictEqual(sections(p), ["mcp", "skills", "plugins", "folders", "tools"]);
  assert.deepStrictEqual(headers(section(p, "mcp")), ["Name", "From", "Version", "On in", ""]);
  assert.strictEqual(moreBtn(section(p, "tools")), null);
});

test("the head: one Add with a menu; while a check is held it is as before, one click to the result", () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  const menu = settingsHeadSpec("library", { libraryFromHost: true });
  assert.deepStrictEqual([menu.action.id, menu.action.label, menu.action.menu, menu.more], ["set-act-library", "Add", true, []]);
  const one = settingsHeadSpec("library", {});
  assert.deepStrictEqual([one.action.id, one.action.label, !!one.action.menu, one.more], ["set-act-library", "Add", false, []]);
  const held = settingsHeadSpec("library", { libraryFromHost: true, libraryCheck: { label: "See the check result\u2026", busy: false } });
  assert.deepStrictEqual([held.action.label, !!held.action.menu, held.more.map((m) => m.label)], ["See the check result\u2026", false, ["Add from this machine\u2026"]]);
});

test("the head menu: both ways, keyboard, Esc gives focus back and does not close the page", () => {
  const p = page();
  const actions = p.doc.createElement("div");
  const btn = p.doc.createElement("button");
  actions.appendChild(btn);
  p.lex("libpAddMenuAttach")(btn);
  const wrap = btn.parent;
  const pop = wrap.querySelector("div.menu");
  btn.onclick();
  const items = pop.querySelectorAll("button.menu-item");
  assert.strictEqual(items.length, 2);
  const plain = pop.querySelectorAll.bind(pop);
  pop.querySelectorAll = (sel) => (sel.startsWith(".menu-item") ? plain("button") : plain(sel));
  const ev = (key) => ({ type: "keydown", key, preventDefault() { this.defaultPrevented = true; } });
  wrap.dispatchEvent(ev("ArrowDown"));
  assert.strictEqual(p.doc.activeElement, items[1]);
  const esc = ev("Escape");
  wrap.dispatchEvent(esc);
  assert.strictEqual(esc.defaultPrevented, true);
  assert.strictEqual(pop.hidden, true);
  assert.strictEqual(p.doc.activeElement, btn);
});
