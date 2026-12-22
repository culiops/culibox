"use strict";
// A project's Library picks of a program folder and of a tool: neither has rows on the two editors yet, and a save from either must
// keep them (a kind a reader does not know is dropped, which would turn the folder or the tool off). The kinds a reader keeps are
// librarymodel.js' LIB_PICK_KINDS. The project page's own Save is pfv-library.test.js'.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage } = require("./phoneeditor.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => (v === undefined ? undefined : JSON.parse(JSON.stringify(v)));

// In the order both editors save in: by kind, then name.
const PICKS = [{ kind: "folder", name: "ops-bin" }, { kind: "mcp", name: "grafana" }, { kind: "skill", name: "pre-flight" }, { kind: "tool", name: "opentofu" }];
const ENTRIES = [
  { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" } },
  { name: "pre-flight", kind: "skill", origin: "shipped", scripts: 0, source: { type: "image" } },
  { name: "ops-bin", kind: "folder", origin: "added", source: { type: "folder", path: "/srv/tools/ops-bin" } },
  { name: "opentofu", kind: "tool", origin: "shipped", source: { type: "release" } },
];
const STORED = { work: { name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", library: PICKS } };

test("the shared list of pick kinds holds every kind a project may pick", () => {
  assert.deepStrictEqual(require("../static/librarymodel.js").LIB_PICK_KINDS, ["mcp", "skill", "plugin", "folder", "tool"]);
});

// The phone editor over phoneeditor.js, with pfv-library.js' loader behind GET /api/library. entries null: the answer never comes.
async function phone(entries) {
  const p = editorPage({ stored: STORED, profiles: [{ name: "work", editable: true, runtime: "box" }] });
  p.box.pfvRegisterEditor = () => {};
  const before = p.box.api;
  p.box.api = async (u, op) => (u !== "/api/library" ? before(u, op) : entries ? { entries } : new Promise(() => {}));
  new vm.Script(read("pfv-library.js"), { filename: "pfv-library.js" }).runInContext(p.ctx);
  p.open("work");
  await p.flush();
  return p;
}

for (const [when, entries] of [["the library lists them", ENTRIES], ["the library lacks them", []], ["the list is still loading", null]]) {
  test("phone editor: an unchanged save keeps a folder pick and a tool pick when " + when, async () => {
    const p = await phone(entries);
    assert.deepStrictEqual(plain(p.run("readForm()").library), PICKS);
    assert.strictEqual(p.run("pfFormIsDirty()"), false);
    await p.run("saveProfile()");
    const puts = p.sent.filter((s) => s[0] === "PUT");
    assert.strictEqual(puts.length, 1, p.said.join("; "));
    assert.deepStrictEqual(plain(puts[0][2].library), PICKS);
  });
}

// The project page's save as data: what the Library block's editor takes from the stored project, hands back, and the block's merge
// writes. No require: the scripts run as the page runs them.
test("project page: an unchanged save of the Library block keeps a folder pick and a tool pick", () => {
  let editor;
  const ctx = vm.createContext({ pfvRegisterEditor: (id, e) => { if (id === "library") editor = e; } });
  for (const f of ["accessmodel.js", "librarymodel.js", "profileview.js", "profileedit.js", "pfv-library.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  ctx.pflLoad = () => null;
  ctx.c = { doc: STORED.work };
  ctx.editor = editor;
  const saved = vm.runInContext('pfvMergeBlock(c.doc, "library", editor.merge({ values: editor.values(c) }))', ctx);
  assert.deepStrictEqual(plain(saved.library), PICKS);
});

test("under node pfvLibPicks reads the same list", () => {
  const PV = require("../static/profileview.js");
  assert.deepStrictEqual(PV.pfvLibPicks(PICKS.concat([{ kind: "widget", name: "w" }, { kind: "tool", name: "opentofu", tokens: ["t"] }])), PICKS);
});
