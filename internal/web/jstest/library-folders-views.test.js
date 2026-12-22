"use strict";
// Library slice 3a, Task 11: a project's program folders on the project page's read view, the phone's editor, New session, the left-out
// lines and the hand-back's review list (mocks F6a, F7, F8 of 2026-12-22). The desktop editor's own tests are pfv-library.test.js'.
// The words are typed from the plan's Words table, not read from the code.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage } = require("./phoneeditor.js");
const { pfvReadView } = require("../static/profileview.js");
const { reachRows, reachSummary, reachLeftOut } = require("../static/spawnpreview.js");
const { mcpLineText, mcpLeftOutLines } = require("../static/accessmodel.js");
const { dropsRow } = require("../static/steerrail.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => (v === undefined ? undefined : JSON.parse(JSON.stringify(v)));
const tick = () => new Promise((r) => setImmediate(r));

const folder = (name, p, programs) => ({ name, kind: "folder", origin: "added", source: { type: "folder" }, path: p, programs, version: {}, scripts: 0, extra: [], on_in: [] });
const ENTRIES = [
  { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" } },
  { name: "pre-flight", kind: "skill", origin: "shipped", scripts: 0, source: { type: "image" } },
  { name: "deploy-tools", kind: "plugin", origin: "added", source: { type: "git" }, plugin: {} },
  folder("ops-scripts", "/home/user/ops/bin", 8),
  folder("release-tools", "/home/user/release/bin", 1),
  folder("old-wrappers", "/home/user/scripts/wrappers", -1),
];
const pick = (kind, name) => ({ kind, name });
const NOT_ON_MACHINE = "The folder is not on this machine.";
// The desktop's own two sentences (W20, W20p). The tick above holds the name, so neither line repeats it.
const VM_LINES = {
  not_shared: "Not shared with the box VM, so a box can't read it.",
  pending: "Added to the box VM folders but not applied yet, so a box can't read it.",
};

// ---------------------------------------------------------------------------------------------------------------------------
// The read view.

// The picks in the order a project is saved in (by kind, then name), which puts folders first: the groups keep the page's own order.
function readView(picks) {
  const doc = { name: "infra-prod", runtime: "box", bin: "claude", library: picks };
  const view = { name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude" };
  return pfvReadView({ view, doc, library: { entries: ENTRIES, tokens: [] } }).blocks.find((b) => b.id === "library").rows;
}

test("the read view lists Program folders after Plugins, with its own count of the folders that are gone", () => {
  assert.deepStrictEqual(readView([pick("folder", "old-wrappers"), pick("folder", "ops-scripts"), pick("mcp", "grafana"), pick("plugin", "deploy-tools"), pick("skill", "pre-flight")]), [
    { kind: "MCP", line: "grafana", attn: "" },
    { kind: "Skills", line: "pre-flight", attn: "" },
    { kind: "Plugins", line: "deploy-tools", attn: "" },
    { kind: "Program folders", line: "old-wrappers, ops-scripts", attn: "1 needs attention" },
  ]);
});

test("a folder the library lacks, or one that is gone, counts under its own group and never under MCP or Skills", () => {
  const rows = readView([pick("folder", "lost"), pick("folder", "old-wrappers"), pick("mcp", "grafana"), pick("skill", "pre-flight")]);
  assert.deepStrictEqual(rows.map((r) => [r.kind, r.attn]), [["MCP", ""], ["Skills", ""], ["Program folders", "2 need attention"]]);
  // With no MCP server on, the count under Skills is still the skills' own.
  assert.deepStrictEqual(readView([pick("folder", "old-wrappers"), pick("skill", "pre-flight")]).map((r) => [r.kind, r.attn]), [["Skills", ""], ["Program folders", "1 needs attention"]]);
  assert.deepStrictEqual(readView([pick("folder", "ops-scripts")]), [{ kind: "Program folders", line: "ops-scripts", attn: "" }]);
  // A missing MCP server still counts where it did.
  assert.deepStrictEqual(readView([pick("folder", "ops-scripts"), pick("mcp", "lost")]).map((r) => [r.kind, r.attn]), [["MCP", "1 needs attention"], ["Program folders", ""]]);
});

// ---------------------------------------------------------------------------------------------------------------------------
// The phone's editor, over phoneeditor.js with no require, as the page runs it.

const STORED = {
  work: {
    name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1",
    library: [pick("folder", "old-wrappers"), pick("folder", "ops-scripts"), pick("mcp", "grafana"), pick("skill", "pre-flight")],
  },
};

// o.vm: path -> the box VM's state (a Mac); absent: off a Mac. o.entries: what GET /api/library answers.
async function phone(o) {
  const opts = o || {};
  const p = editorPage({ stored: STORED, profiles: [{ name: "work", editable: true, runtime: "box" }] });
  p.box.stEntries = [];
  p.box.pfvRegisterEditor = () => {};
  const asked = [];
  if (opts.vm) p.box.vmrpCheck = (path) => { asked.push(path); return Promise.resolve(opts.vm[path] ? { state: opts.vm[path], folder: path } : null); };
  const before = p.box.api;
  p.box.api = async (u, op) => (u === "/api/library" ? { entries: opts.entries || ENTRIES } : before(u, op));
  new vm.Script(read("pfv-library.js"), { filename: "pfv-library.js" }).runInContext(p.ctx);
  p.open("work");
  await p.flush();
  for (let i = 0; i < 5; i++) await tick();
  p.asked = asked;
  return p;
}
// The list as text rows: "# group", "[x] name" and " -- line" for a problem line. The token ticks' own place under an MCP row is skipped.
const rows = (p) => p.$("pf-lib-list").children.filter((n) => !n.className.split(" ").includes("pf-lib-toks")).map((n) => {
  if (n.tag !== "label") return "# " + n.textContent;
  const t = n.querySelector(".pf-st-text");
  const need = t.querySelector(".lib-need");
  return (n.querySelector("input").checked ? "[x] " : "[ ] ") + t.children[0].textContent + (need ? " -- " + need.textContent : "");
});
const folderRows = (p) => { const r = rows(p); return r.slice(r.indexOf("# Program folders")); };
const rowOf = (p, name) => p.$("pf-lib-list").children.find((n) => n.tag === "label" && n.querySelector(".pf-st-text").children[0].textContent === name);
const tickRow = (p, name, on) => {
  const cb = rowOf(p, name).querySelector("input");
  cb.checked = on;
  cb.dispatchEvent({ type: "change" });
};

test("phone: Program folders is the last group, a tick per folder, and a ticked folder that is gone says so", async () => {
  const p = await phone();
  assert.deepStrictEqual(rows(p), [
    "# MCP servers", "[x] grafana", "# Skills", "[x] pre-flight", "# Plugins", "[ ] deploy-tools",
    "# Program folders", "[x] ops-scripts", "[ ] release-tools", "[x] old-wrappers -- " + NOT_ON_MACHINE,
  ]);
  // The phone's rows are ticks and words only: no path, no chip, no action.
  const t = rowOf(p, "old-wrappers").querySelector(".pf-st-text");
  assert.deepStrictEqual(t.children.map((c) => c.textContent), ["old-wrappers", NOT_ON_MACHINE]);
  assert.strictEqual(p.$("pf-lib-list").querySelectorAll("button").length, 0);
  tickRow(p, "old-wrappers", false);
  assert.deepStrictEqual(folderRows(p), ["# Program folders", "[x] ops-scripts", "[ ] release-tools", "[ ] old-wrappers"]);
});

test("phone: readForm keeps the folder picks, ticking adds one, and a save without touching them sends them", async () => {
  const p = await phone();
  assert.deepStrictEqual(plain(p.run("readForm()").library), STORED.work.library);
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  await p.run("saveProfile()");
  assert.deepStrictEqual(plain(p.sent.filter((s) => s[0] === "PUT")[0][2].library), STORED.work.library);
  const q = await phone();
  tickRow(q, "release-tools", true);
  assert.deepStrictEqual(plain(q.run("readForm()").library).filter((x) => x.kind === "folder").map((x) => x.name), ["old-wrappers", "ops-scripts", "release-tools"]);
});

test("phone: a folder pick the library lacks is drawn under Program folders, ticked", async () => {
  const p = await phone({ entries: ENTRIES.filter((e) => e.kind !== "folder") });
  assert.deepStrictEqual(folderRows(p), ["# Program folders", "[x] old-wrappers -- Not in the library.", "[x] ops-scripts -- Not in the library."]);
});

test("phone on a Mac: a ticked folder the box VM cannot read says the desktop's sentence for its state, with no share link", async () => {
  for (const state of ["not_shared", "pending"]) {
    const p = await phone({ vm: { "/home/user/ops/bin": state, "/home/user/release/bin": state } });
    assert.deepStrictEqual(folderRows(p), [
      "# Program folders", "[x] ops-scripts -- " + VM_LINES[state], "[ ] release-tools", "[x] old-wrappers -- " + NOT_ON_MACHINE,
    ], state);
    assert.strictEqual(p.$("pf-lib-list").querySelectorAll("button").length, 0);
    assert.ok(!p.asked.includes("/home/user/scripts/wrappers"), "a folder that is gone is not asked about");
    tickRow(p, "release-tools", true);
    assert.strictEqual(folderRows(p)[2], "[x] release-tools -- " + VM_LINES[state], state);
  }
});

test("phone.css: a row with a second line keeps clear of its neighbours", () => {
  assert.match(read("phone.css"), /#pf-lib-block \.pf-st-text \{[^}]*padding: var\(--sp-2\) 0;/);
});

test("phone on a Mac: a shared folder says nothing", async () => {
  const p = await phone({ vm: { "/home/user/ops/bin": "shared" } });
  assert.strictEqual(folderRows(p)[1], "[x] ops-scripts");
});

// ---------------------------------------------------------------------------------------------------------------------------
// The left-out lines (W30a-e).

const drop = (code, name, over) => Object.assign({ kind: "folder", name: name === undefined ? "ops" : name, code }, over);
const WHY = "CuliBox cannot use its folder: it holds a socket or a named pipe";
const LINES = [
  [drop("folder_gone"), "ops \u2014 its folder is not on this machine"],
  [drop("folder_writable"), "ops \u2014 a box can change its folder"],
  [drop("folder_not_shared"), "ops \u2014 its folder is not shared with the box VM"],
  // The server sends this one's words: they name what is wrong with the folder.
  [drop("folder_unsafe", "ops", { reason: WHY }), "ops \u2014 " + WHY],
  [drop("folder_overlap"), "ops \u2014 this project can already read its folder"],
  [drop("not_in_library"), "ops \u2014 is not in the library"],
];
const noKind = (d) => Object.assign({}, d, { kind: undefined });

test("mcpLineText words each folder code, and mcpLeftOutLines passes the reason on for folder_unsafe alone", () => {
  for (const [d, want] of LINES) assert.deepStrictEqual(mcpLeftOutLines([noKind(d)], null, "").lines.map((l) => l.text), [want], d.code);
  assert.strictEqual(mcpLineText({ name: "ops", code: "folder_unsafe" }, false), "ops \u2014 not available in this box", "no words from the server");
  assert.strictEqual(mcpLeftOutLines([noKind(drop("folder_gone", "ops", { reason: "other words" }))], null, "").lines[0].text, "ops \u2014 its folder is not on this machine");
});

test("a running session's rail words a folder drop as New session does, and offers no Allow", () => {
  for (const [d, want] of LINES) {
    const r = dropsRow({ id: "s1", bundle_drops: [Object.assign({ reason: "engine words" }, d)] });
    assert.strictEqual(r.v, want, d.code);
    assert.strictEqual(r.home, undefined, "no Access link: there is nothing to allow");
    assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [Object.assign({ reason: "engine words" }, d)] }, { skipCoded: true }).v, want, "the Access tab keeps it");
  }
  assert.strictEqual(dropsRow({ bundle_drops: [drop("folder_gone", "")] }), null, "a nameless coded drop draws nothing");
});

// ---------------------------------------------------------------------------------------------------------------------------
// New session.

const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", network: "allowlist", editable: true };
const LIB = {
  mcp: [{ name: "grafana", entry: "grafana" }], skills: ["pre-flight"], plugins: ["deploy-tools"], folders: [{ name: "ops-scripts", programs: 8 }],
  left_out: [drop("folder_gone", "old-wrappers"), drop("folder_writable", "team-scripts")],
};
const input = (library, over) => Object.assign({ tier: "box", profile: PROFILE, meta: {}, cwd: "~/infra", mcpRows: reachLeftOut(null, library), library }, over);
const parts = (library) => reachSummary(input(library));
const words = (library) => parts(library).map((p) => p.t).filter((t) => /folder|^library:/.test(t));
const libRow = (library, over) => reachRows(input(library, over)).find((r) => r.id === "library");

test("New session: the Library row names the folders that will load after Folders, then each left-out folder's line", () => {
  const r = libRow(LIB);
  assert.strictEqual(r.v, "MCP grafana \u00b7 Skills pre-flight \u00b7 Plugins deploy-tools \u00b7 Folders ops-scripts");
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.text), ["old-wrappers \u2014 its folder is not on this machine", "team-scripts \u2014 a box can change its folder"]);
  assert.ok(r.libLines.lines.every((l) => l.allow === false));
  assert.strictEqual(reachRows(input(LIB)).find((x) => x.id === "mcp"), undefined, "a folder is never an MCP server");
  assert.strictEqual(reachLeftOut(null, LIB), null);
});

test("New session: the lines keep the groups' order, skills then plugins then folders", () => {
  const r = libRow({ mcp: [], skills: [], folders: [], left_out: [
    drop("folder_gone", "f"), { kind: "plugin", name: "p", code: "image" }, { kind: "skill", name: "s", code: "not_in_library" },
  ] });
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.name), ["s", "p", "f"]);
});

test("New session: the summary counts 1 folder or N folders, and N folders left out in amber only when there are some", () => {
  assert.deepStrictEqual(words(LIB), ["library: 1 MCP server, 1 skill, 1 plugin, 1 folder", "2 folders left out"]);
  const amber = parts(LIB).find((p) => p.t === "2 folders left out");
  assert.strictEqual(amber.tone, "warn");
  assert.notStrictEqual(amber.closed, true, "it is drawn with the box open too");
  assert.deepStrictEqual(words(Object.assign({}, LIB, { folders: [{ name: "a" }, { name: "b" }], left_out: [drop("folder_gone")] })), ["library: 1 MCP server, 1 skill, 1 plugin, 2 folders", "1 folder left out"]);
  assert.deepStrictEqual(words(Object.assign({}, LIB, { left_out: [] })), ["library: 1 MCP server, 1 skill, 1 plugin, 1 folder"]);
});

test("New session: a preview of folders alone, or of left-out folders alone, still draws the row; Host draws neither", () => {
  const only = { mcp: [], skills: [], folders: [{ name: "ops-scripts" }], left_out: [] };
  assert.strictEqual(libRow(only).v, "Folders ops-scripts");
  const gone = { mcp: [], skills: [], folders: [], left_out: [drop("folder_gone")] };
  assert.strictEqual(libRow(gone).v, "");
  assert.strictEqual(libRow(gone).libLines.lines.length, 1);
  assert.deepStrictEqual(words(gone), ["1 folder left out"]);
  assert.strictEqual(libRow(LIB, { tier: "host" }), undefined);
  assert.deepStrictEqual(reachSummary(input(LIB, { tier: "host" })).map((p) => p.t).filter((t) => /folder/.test(t)), []);
});

test("New session with no require: the folder words come from libraryfolders.js as the page loads it", () => {
  const ctx = vm.createContext({});
  const order = [...read("index.html").matchAll(/<script src="\/([\w-]+\.js)"/g)].map((m) => m[1]);
  const need = ["fsops.js", "tier.js", "libraryfolders.js", "accessmodel.js", "librarymodel.js", "spawnpreview.js"];
  for (const f of order.filter((s) => need.includes(s))) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  ctx.input = input(LIB);
  const got = plain(vm.runInContext("[reachSummary(input).map((p) => p.t), reachRows(input).find((r) => r.id === 'library').v]", ctx));
  assert.ok(got[0].includes("library: 1 MCP server, 1 skill, 1 plugin, 1 folder") && got[0].includes("2 folders left out"), JSON.stringify(got[0]));
  assert.ok(got[1].endsWith("Folders ops-scripts"), got[1]);
});

test("spawnpanel.js keeps the preview's folders: it rebuilds the reply field by field", async () => {
  const src = read("spawnpanel.js");
  const at = src.indexOf("function spawnLibFetch(");
  const ctx = vm.createContext({ api: async () => LIB, deadlineSignal: () => undefined, renderSpawnReach: () => {}, encodeURIComponent, Array,
    setTimeout: () => 0, clearTimeout: () => {}, PENDING_DELAY_MS: 300 });
  vm.runInContext(src.match(/^const spawnLib = .*$/m)[0] + "\n" + src.slice(at, src.indexOf("\n}\n", at) + 2), ctx);
  vm.runInContext('spawnLibFetch({ name: "infra-prod" }, "")', ctx);
  await tick();
  assert.deepStrictEqual(plain(vm.runInContext('spawnLibFetch({ name: "infra-prod" }, "")', ctx)).folders, LIB.folders);
});
