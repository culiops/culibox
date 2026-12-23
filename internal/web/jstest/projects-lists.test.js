"use strict";
// The grouped lists (#414 Task 1), run for real: the desktop New session list (spawnpanel.js renderSpawnPlist), the phone's
// Start from select (app.js loadProfiles, spawnAdoptProfile, renderProfileSeg) and the keyboard walk between groups. The
// other jstest files that touch these pin source text; this one runs the code against a small fake DOM (the repo has no
// jsdom), beside the real spawnpreview.js / spawnpanel.js / spawnform.js, with app.js's functions cut out by name.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");

function fnSource(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// A fake DOM with the parts these functions use: children, classes, dataset, [hidden], focus, and the one-compound
// selectors they query with (tag#id.class.class:not([hidden])).
class El {
  constructor(tag) {
    this.tag = tag; this.children = []; this.parent = null; this.className = ""; this.attrs = {}; this.dataset = {};
    this.hidden = false; this._text = ""; this.label = ""; this.value = ""; this.title = ""; this.id = "";
    this._picked = null; this.events = [];
  }
  get textContent() { return this._text + this.children.map((c) => c.textContent).join(""); }
  set textContent(t) { this.children = []; this._text = String(t); }
  _adopt(cs) { return cs.map((c) => { const n = typeof c === "string" ? Object.assign(new El("#text"), { _text: c }) : c; if (n.parent) n.remove(); n.parent = this; return n; }); }
  append(...cs) { this.children.push(...this._adopt(cs)); }
  prepend(...cs) { this.children.unshift(...this._adopt(cs)); }
  replaceChildren(...cs) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this._text = ""; this._picked = null; this.append(...cs); }
  remove() { if (this.parent) { this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; } }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  get classList() {
    const n = this;
    const set = () => new Set(n.className.split(/\s+/).filter(Boolean));
    return {
      add: (c) => { n.className = [...set().add(c)].join(" "); },
      remove: (c) => { const s = set(); s.delete(c); n.className = [...s].join(" "); },
      toggle: (c, on) => { const s = set(); if (on === undefined ? !s.has(c) : on) s.add(c); else s.delete(c); n.className = [...s].join(" "); },
      contains: (c) => set().has(c),
    };
  }
  _match(sel) {
    const m = /^([a-z]+)?(?:#([\w-]+))?((?:\.[\w-]+)*)(:not\(\[hidden\]\))?$/.exec(sel);
    assert.ok(m, "the fake DOM cannot match " + sel);
    if (m[1] && this.tag !== m[1]) return false;
    if (m[2] && this.id !== m[2]) return false;
    const cls = this.className.split(/\s+/);
    if (m[3] && !m[3].split(".").filter(Boolean).every((c) => cls.includes(c))) return false;
    if (m[4] && this.hidden) return false;
    return true;
  }
  querySelectorAll(sel) { const out = []; const walk = (n) => { for (const c of n.children) { if (c._match(sel)) out.push(c); walk(c); } }; walk(this); return out; }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  find(cls) { return this.querySelectorAll("." + cls); }
  focus() { El.focused = this; }
  addEventListener() {}
  dispatchEvent(e) { this.events.push(e.type); }
  // <select>: .options walks into optgroups; .value is the picked option's, the first option's after a rebuild, "" for a value no option has.
  get options() { return this.querySelectorAll("option"); }
}
// select.value as a browser has it, defined on the instances that are selects.
function select() {
  const s = new El("select");
  Object.defineProperty(s, "value", {
    get() { const o = this.options; if (this._picked === null) return o.length ? o[0].value : ""; return o.some((x) => x.value === this._picked) ? this._picked : ""; },
    set(v) { this._picked = String(v); },
  });
  return s;
}

const HOME = "/home/u";
const proj = (name, extra) => Object.assign({ name, source: "runtime", editable: true, default_cwd: HOME + "/code/" + name }, extra);
const tmpl = (name, extra) => Object.assign({ name, source: "runtime", editable: true }, extra);
const SIX_AND_THREE = [
  proj("work", { aws_connections: ["staging-read"], tokens: ["grafana-prod"] }), proj("alpha"), proj("zeta"), proj("beta"), proj("gamma"), proj("delta"),
  { name: "claude", source: "config", editable: false, bin: "claude", claude: true }, { name: "bash", source: "builtin", bin: "/bin/bash" }, tmpl("mine"),
];

function page(list) {
  const els = { "spawn-plist": new El("div"), agent: select(), "agent-seg": new El("div") };
  const doc = { createElement: (t) => new El(t), createElementNS: (ns, t) => new El(t) };
  const box = {
    document: doc, console, window: { HOME_DIR: HOME }, Event: function Event(type) { this.type = type; }, profiles: list, boxRuntime: "sysbox-runc", metaLoaded: true,
    boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "", boxInstallUrl: "",
    $: (id) => els[id] || els["spawn-plist"].querySelector("#" + id), notHomeLine: () => "", notHomeTitle: () => "", notHomeLabel: () => "", openSpawnDialog: () => {}, isSubmitHotkey: () => false, IS_MAC: false,
    drawerDesktop: () => true, selectedProfile: null,
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["fsops.js", "profileview.js", "icons.js", "iconmap.js", "svgicon.js", "claudemark.js", "spawnpreview.js", "spawnform.js", "tier.js", "spawnpanel.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { ctx, els, box, run: (code) => vm.runInContext(code, ctx) };
}
const texts = (nodes) => nodes.map((n) => n.textContent);
const rowNamed = (pg, name) => pg.els["spawn-plist"].find("sp-item").find((r) => r.dataset.name === name);

test("New session list: Projects then Templates headings, no Profile heading, a project row is name, folder, touch line", () => {
  const pg = page(SIX_AND_THREE);
  pg.els.agent.append(Object.assign(new El("option"), { value: "work" }));
  pg.ctx.renderSpawnPlist();
  const host = pg.els["spawn-plist"];
  assert.deepStrictEqual(texts(host.find("sp-grp")), ["Projects", "Templates"]);
  assert.strictEqual(host.find("sp-head").length, 0);
  assert.deepStrictEqual(texts(host.find("sp-item").map((r) => r.find("sp-name")[0])), ["alpha", "beta", "delta", "gamma", "work", "zeta", "claude", "bash", "mine"]);
  assert.deepStrictEqual(rowNamed(pg, "work").children.map((c) => c.textContent), ["work", "~/code/work", "aws staging-read · tok grafana-prod"]);
  assert.deepStrictEqual(rowNamed(pg, "mine").children.map((c) => c.textContent), ["mine", ""], "a template row has no folder line");
  // The selection (#agent) is marked.
  assert.deepStrictEqual(host.find("sp-item").filter((r) => r.className.includes("sel")).map((r) => r.dataset.name), ["work"]);
});

// UI simplify U11: Desk is a place to work, not a template to copy: it is the last row under Projects, with its folder like the others.
test("New session list: Desk is the last row under Projects, with its folder; the phone's select keeps it where it was", () => {
  const desk = { name: "desk", source: "builtin", desk: true, editable: true, default_cwd: HOME + "/culibox" };
  const pg = page([desk].concat(SIX_AND_THREE));
  pg.ctx.renderSpawnPlist();
  const rows = pg.els["spawn-plist"].find("sp-item");
  assert.deepStrictEqual(rows.map((r) => r.dataset.name), ["alpha", "beta", "delta", "gamma", "work", "zeta", "desk", "claude", "bash", "mine"]);
  assert.strictEqual(rowNamed(pg, "desk").dataset.group, "projects", "a search that leaves only Desk keeps the Projects heading");
  assert.deepStrictEqual(texts(rowNamed(pg, "desk").find("sp-folder")), ["~/culibox"]);
  // The phone's Start from select and its Settings list are not this list's: they group without Desk among the projects.
  assert.match(fnSource(APP, "loadProfiles"), /pfGroups\(profiles, window\.HOME_DIR \|\| ""\)/);
  assert.match(fnSource(APP, "renderProfileList"), /pfGroups\(profiles, window\.HOME_DIR \|\| ""\)/);
});

test("New session list: the search box (9 rows) says Search and is named for projects and templates", () => {
  const pg = page(SIX_AND_THREE);
  pg.ctx.renderSpawnPlist();
  const input = pg.els["spawn-plist"].querySelector("#sp-search");
  assert.ok(input, "9 rows >= PLIST_SEARCH_MIN");
  assert.strictEqual(input.placeholder, "Search");
  assert.strictEqual(input.attrs["aria-label"], "Search projects and templates");
  // Fewer than the threshold: no box.
  const few = page(SIX_AND_THREE.slice(0, 3));
  few.ctx.renderSpawnPlist();
  assert.strictEqual(few.els["spawn-plist"].querySelector("#sp-search"), null);
});

test("ArrowDown from the last Project row focuses the first Template row; ArrowUp comes back; a hidden row is skipped", () => {
  const pg = page(SIX_AND_THREE);
  pg.ctx.renderSpawnPlist();
  const rows = pg.els["spawn-plist"].find("sp-item");
  const key = (row, k) => row.onkeydown({ key: k, preventDefault() {} });
  key(rows[5], "ArrowDown"); // zeta, the last project
  assert.strictEqual(El.focused.dataset.name, "claude");
  key(rows[6], "ArrowUp");
  assert.strictEqual(El.focused.dataset.name, "zeta");
  rows[6].hidden = true; // claude filtered out
  key(rows[5], "ArrowDown");
  assert.strictEqual(El.focused.dataset.name, "bash");
  key(rows[0], "ArrowUp");
  assert.strictEqual(El.focused, pg.els["spawn-plist"].querySelector("#sp-search"), "ArrowUp from the first row goes back to the search box");
});

test("a filter with no match shows Nothing matches; a group with no row left loses its heading", () => {
  const pg = page(SIX_AND_THREE);
  pg.ctx.renderSpawnPlist();
  const host = pg.els["spawn-plist"];
  const input = host.querySelector("#sp-search");
  const set = (q) => { input.value = q; pg.ctx.spawnPlistFilter(); };
  set("zz");
  assert.deepStrictEqual(texts(host.find("sp-empty")), ['Nothing matches "zz"']);
  assert.strictEqual(host.querySelectorAll("button.sp-item:not([hidden])").length, 0);
  assert.ok(host.find("sp-grp").every((h) => h.hidden), "no heading over nothing");
  set("alpha");
  assert.strictEqual(host.find("sp-empty").length, 0);
  assert.deepStrictEqual(host.find("sp-grp").map((h) => [h.textContent, h.hidden]), [["Projects", false], ["Templates", true]]);
  set("claude");
  assert.deepStrictEqual(host.find("sp-grp").map((h) => [h.textContent, h.hidden]), [["Projects", true], ["Templates", false]]);
  set("");
  assert.ok(host.find("sp-grp").every((h) => !h.hidden));
  assert.strictEqual(host.querySelectorAll("button.sp-item:not([hidden])").length, 9);
});

test("search finds a project by its folder, and a private-copy project by its clone_of repo", () => {
  const list = SIX_AND_THREE.concat([proj("claude-repo", { clone_of: HOME + "/work/culiops-repo", default_cwd: HOME + "/box-clones/claude-repo" })]);
  const pg = page(list);
  pg.ctx.renderSpawnPlist();
  const host = pg.els["spawn-plist"];
  const input = host.querySelector("#sp-search");
  const shown = (q) => { input.value = q; pg.ctx.spawnPlistFilter(); return host.querySelectorAll("button.sp-item:not([hidden])").map((r) => r.dataset.name); };
  // (a) a segment of the folder line, which is in no name and in no touch line
  assert.deepStrictEqual(shown("code/work"), ["work"]);
  assert.deepStrictEqual(shown("~/code"), ["alpha", "beta", "delta", "gamma", "work", "zeta"]);
  // (b) the private copy's source: its folder line is clone_of, so its repo name finds it (the copy dir, box-clones, is not shown)
  assert.deepStrictEqual(shown("culiops-repo"), ["claude-repo"]);
  assert.deepStrictEqual(shown("box-clones"), [], "only what the row shows is searched");
  // a template has no folder line and still matches by name
  assert.deepStrictEqual(shown("mine"), ["mine"]);
  assert.strictEqual(host.find("sp-empty").length, 0);
});

test("an empty group has no heading", () => {
  const onlyTemplates = page([{ name: "claude", source: "config" }, tmpl("mine")]);
  onlyTemplates.ctx.renderSpawnPlist();
  assert.deepStrictEqual(texts(onlyTemplates.els["spawn-plist"].find("sp-grp")), ["Templates"]);
  const onlyProjects = page([proj("a")]);
  onlyProjects.ctx.renderSpawnPlist();
  assert.deepStrictEqual(texts(onlyProjects.els["spawn-plist"].find("sp-grp")), ["Projects"]);
});

// --- the phone's Start from select (Review Focus 4) ---------------------------------------------------------------------

function appPage(list) {
  const pg = page(list);
  const seg = { calls: [] };
  Object.assign(pg.box, {
    api: async () => pg.box.profiles, deadlineSignal: () => undefined, notHomeToasts() {}, renderOptions() {}, renderProfileList() {}, renderPfNotHome() {}, refreshEmptyState() {},
    renderTierPick() {}, setTimeout: () => 0,
    buildSeg: (el, items, value, onPick) => { seg.calls.push({ items, value }); seg.pick = onPick; },
    profileFitsAsSeg: (n) => n <= 4,
  });
  vm.runInContext(["loadProfiles", "spawnAdoptProfile", "renderProfileSeg"].map((n) => fnSource(APP, n)).join("\n"), pg.ctx);
  return { pg, seg };
}
const groupsOf = (sel) => sel.children.map((g) => [g.tag, g.label, g.children.map((o) => o.value)]);

test("loadProfiles fills #agent with a Projects and a Templates optgroup, and a refill keeps the pick", async () => {
  const { pg } = appPage(SIX_AND_THREE);
  const sel = pg.els.agent;
  assert.strictEqual(await pg.run("loadProfiles()"), true);
  assert.deepStrictEqual(groupsOf(sel), [
    ["optgroup", "Projects", ["alpha", "beta", "delta", "gamma", "work", "zeta"]],
    ["optgroup", "Templates", ["claude", "bash", "mine"]],
  ]);
  assert.strictEqual(sel.options.length, 9, "the options are all inside a group");
  sel.value = "mine";
  await pg.run("loadProfiles()");
  assert.strictEqual(sel.value, "mine", "a template pick survives the refill");
  sel.value = "gamma";
  await pg.run("loadProfiles()");
  assert.strictEqual(sel.value, "gamma", "a project pick survives the refill");
  // A pick that is gone falls back to the first option, as a select does.
  sel.value = "gamma";
  pg.box.profiles = SIX_AND_THREE.filter((p) => p.name !== "gamma");
  await pg.run("loadProfiles()");
  assert.strictEqual(sel.value, "alpha");
});

test("loadProfiles draws no empty optgroup", async () => {
  const { pg } = appPage([tmpl("a"), tmpl("b")]);
  await pg.run("loadProfiles()");
  assert.deepStrictEqual(groupsOf(pg.els.agent), [["optgroup", "Templates", ["a", "b"]]]);
});

test("spawnAdoptProfile puts the new option inside its group: a folder in Projects, none in Templates, a missing group is made", async () => {
  const { pg } = appPage(SIX_AND_THREE);
  const sel = pg.els.agent;
  await pg.run("loadProfiles()");
  pg.box.profiles = SIX_AND_THREE.concat([proj("new-proj", { clone_of: HOME + "/repo" }), tmpl("new-tpl")]);
  pg.run("spawnAdoptProfile('new-proj', true)");
  assert.deepStrictEqual(sel.children.map((g) => g.tag), ["optgroup", "optgroup"], "no bare option beside the groups");
  assert.ok(sel.children[0].children.map((o) => o.value).includes("new-proj"), "inside Projects");
  assert.strictEqual(sel.value, "new-proj");
  assert.deepStrictEqual(sel.events, ["change"], "pick = true fires the change event");
  pg.run("spawnAdoptProfile('new-tpl')");
  assert.ok(sel.children[1].children.map((o) => o.value).includes("new-tpl"), "inside Templates");
  pg.run("spawnAdoptProfile('new-proj')");
  assert.strictEqual(sel.options.filter((o) => o.value === "new-proj").length, 1, "once, however often it is adopted");
  assert.strictEqual(sel.value, "new-proj");

  // Only templates so far: the Projects group is made, and goes first.
  const only = appPage([tmpl("a")]);
  await only.pg.run("loadProfiles()");
  only.pg.box.profiles = [tmpl("a"), proj("p")];
  only.pg.run("spawnAdoptProfile('p')");
  assert.deepStrictEqual(groupsOf(only.pg.els.agent), [["optgroup", "Projects", ["p"]], ["optgroup", "Templates", ["a"]]]);
});

test("with four profiles or fewer the seg's pick still sets #agent's value and fires change", async () => {
  const { pg, seg } = appPage([proj("a"), proj("b"), tmpl("c")]);
  await pg.run("loadProfiles()");
  pg.els.agent.value = "b";
  pg.run("renderProfileSeg()");
  assert.strictEqual(pg.els["agent-seg"].hidden, false);
  assert.strictEqual(pg.els.agent.hidden, true);
  assert.strictEqual(seg.calls.at(-1).value, "b", "the seg shows what the select holds");
  assert.deepStrictEqual(seg.calls.at(-1).items.map((i) => i.value).sort(), ["a", "b", "c"]);
  seg.pick("c");
  assert.strictEqual(pg.els.agent.value, "c", "the option is inside an optgroup and is still found");
  assert.deepStrictEqual(pg.els.agent.events, ["change"]);
});
