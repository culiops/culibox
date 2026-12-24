"use strict";
// Library slice 3a (desktop): the Library tab's "Program folders" table and the add step of a folder (libraryfolders.js, with
// the pieces it changes in librarypage.js, librarymodel.js, libraryhost.js, settingshead.js and desktop.css). The page's scripts run in
// one vm context in index.html's order with NO require, as the browser runs them. The fixtures use the field names Go sends
// (internal/library/folderinv.go).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const SCRIPTS = [...read("index.html").matchAll(/<script src="\/([\w-]+\.js)"/g)].map((m) => m[1]);
const NEEDED = ["shellnest.js", "vmfolders.js", "libraryfolders.js", "librarytools.js", "librarypage.js", "libraryupdates.js", "libraryplugins.js", "libraryhost.js", "accessmodel.js", "librarymodel.js"];

const folder = (name, p, programs, onIn) => ({ name, kind: "folder", origin: "added", source: { type: "folder" }, path: p, programs, version: {}, scripts: 0, extra: [], on_in: onIn });
const FOLDERS = [
  folder("ops-scripts", "/home/user/ops/bin", 8, ["infra-prod"]),
  folder("release-tools", "/home/user/work/platform/release-engineering/tools/bin", 1, []),
  folder("old-wrappers", "/home/user/scripts/wrappers", -1, ["infra-prod"]),
];
const APP = { name: "1cost", kind: "app", origin: "shipped", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };

const CHECK = {
  check: "f1", kind: "folder", name: "ops-scripts",
  folder: {
    path: "/home/user/ops/bin", name: "ops-scripts",
    programs: [
      { name: "cost-report.rb", interp: "ruby", interp_in_box: false },
      { name: "deploy", interp: "sh", interp_in_box: true },
      { name: "jq", box_has: true },
      { name: "notify", other_system: true },
    ],
    links: [{ name: "tf", target: "/usr/local/bin/terraform", outside: true }, { name: "k", target: "kubectl-1.30", outside: false }],
    secrets: [{ path: "deploy.env", by_name: true, by_content: false }, { path: "lib/registry-login.sh", by_name: false, by_content: true }],
    probe_failed: false, partial: false, secrets_partial: false,
  },
};
const checkWith = (over) => Object.assign({}, CHECK, { folder: Object.assign({}, CHECK.folder, over) });
const BARE = checkWith({ programs: [], links: [], secrets: [] });

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const byId = {};
  for (const id of ["library-body", "library-err"]) { const n = doc.createElement("div"); n.id = id; byId[id] = n; }
  const modal = doc.createElement("dialog");
  modal.id = "ask-modal"; modal.open = false; byId["ask-modal"] = modal;
  const askBody = doc.createElement("div");
  const askExtra = doc.createElement("div"); askExtra.id = "ask-extra"; askBody.appendChild(askExtra); byId["ask-extra"] = askExtra;
  const askInput = doc.createElement("input"); askInput.id = "ask-input"; askBody.appendChild(askInput); byId["ask-input"] = askInput;
  const askOk = doc.createElement("button"); askOk.id = "ask-ok"; byId["ask-ok"] = askOk;
  for (const id of ["set-act-library", "set-act-library-host"]) { const b = doc.createElement("button"); b.id = id; byId[id] = b; }
  doc.getElementById = (id) => byId[id] || null;
  let current = null;
  modal.close = (v) => { if (current) { const c = current; current = null; modal.open = false; c.resolve({ outcome: v === "confirm" ? "confirm" : "cancel", value: askInput.value }); } };
  const box = Object.assign({
    asks: [], pendings: [], fetched: [], links: [],
    askDialog: (opts) => new Promise((resolve) => {
      askInput.value = opts.input ? (opts.value || "") : ""; askInput.oninput = null; askOk.disabled = false; askOk.textContent = opts.confirmLabel || "OK";
      modal.open = true;
      askExtra.replaceChildren(...(opts.extra || []));
      const a = { opts, resolve: (v) => { modal.open = false; current = null; resolve(v); }, input: askInput, ok: askOk };
      current = a; box.asks.push(a);
    }),
    withPending: (el, label, fn) => { box.pendings.push({ el, label }); return fn(); },
    fetch: async (url) => { box.fetched.push(url); return { ok: true, status: 200, text: async () => "file text", json: async () => ({}) }; },
    // safetyhome.js' button, recorded: what "Share this folder…" would open.
    safetyHomeLink: (label, state, ctx, opts) => { const b = doc.createElement("button"); b.className = "btn " + opts.cls; b.textContent = label; box.links.push({ label, state, ctx: Object.assign({}, ctx), inAsk: opts.inAsk === true }); return b; },
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON, Date, Set,
    pendingRegion: () => () => {},
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of SCRIPTS.filter((s) => NEEDED.includes(s))) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, byId, modal, ctx, body: byId["library-body"], lex: (name) => vm.runInContext(name, ctx), run: (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx)) };
}

// An api double that records [path, method, body] and answers per "METHOD path" (an Error is thrown; a list is used one by one).
function libApi(answers, view) {
  const calls = [];
  const api = async (p, o) => {
    const method = (o && o.method) || "GET";
    calls.push([p, method, o && o.body ? JSON.parse(o.body) : undefined]);
    let a = answers && answers[method + " " + p];
    if (Array.isArray(a)) a = a.shift();
    if (a instanceof Error) throw a;
    if (a !== undefined) return a;
    if (p === "/api/library/add") return { added: [] };
    if (p === "/api/library/host") return {};
    if (method === "DELETE") return null;
    return view || { entries: FOLDERS };
  };
  return { api, calls };
}
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status });
const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const tick = () => new Promise((r) => setImmediate(r));
const last = (p) => p.box.asks[p.box.asks.length - 1];
async function asks(p, n) { for (let i = 0; i < 30 && p.box.asks.length < n; i++) await tick(); assert.strictEqual(p.box.asks.length, n); return last(p); }
function answer(ask, outcome, value) {
  if (value !== undefined) ask.input.value = value;
  ask.ok.disabled = false;
  ask.resolve({ outcome, value: ask.input.value });
}
const plain = (v) => JSON.parse(JSON.stringify(v));
const section = (p, key) => p.body.children.find((s) => s.getAttribute("data-group") === key);
const rows = (sec) => sec.querySelectorAll("tbody.crow").map((tb) => tb.children[0]);
// The step 2 grid: label -> value node.
function grid(ask) {
  const kvs = ask.opts.extra[0];
  const out = {};
  for (let i = 0; i < kvs.children.length; i += 2) out[kvs.children[i].textContent] = kvs.children[i + 1];
  return out;
}
// The lines of a step 2 value, each with its tone.
const lines = (cell) => cell.children[0].children.map((n) => [n.textContent, classes(n).includes("lib-warn") ? "amber" : classes(n).includes("libf-muted") ? "muted" : ""]);

// toStep2: run "Add from somewhere else" with a typed path up to its step 2.
async function toStep2(check, answers) {
  const L = libApi(Object.assign({ "POST /api/library/check": check }, answers));
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "/home/user/ops/bin");
  const ask = await asks(p, 2);
  return { L, p, flow, ask };
}

// ---------------------------------------------------------------------------------------------------------------------------
// The table and its model.

test("the kind's words are the founder's name, and libraryfolders.js loads before librarypage.js", () => {
  const p = page();
  assert.strictEqual(p.lex("LIBF_KIND"), "Program folders");
  assert.strictEqual(p.lex("LIBF_KIND_ONE"), "program folder");
  assert.ok(SCRIPTS.indexOf("libraryfolders.js") >= 0 && SCRIPTS.indexOf("libraryfolders.js") < SCRIPTS.indexOf("librarypage.js"));
});

// UI simplify slice E: an empty table is not drawn; the empty kinds share one line, after Apps.
test("the tables are Program folders, Tools, then Apps among MCP servers, with the empty kinds in one line after them", async () => {
  const p = page({ api: libApi({}, { entries: FOLDERS.concat(APP) }).api });
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(p.body.children.map((s) => s.getAttribute("data-group")), ["mcp", "folders", "tools", "apps", "none"]);
  const sec = section(p, "folders");
  const h2 = sec.children[0].children[0];
  assert.strictEqual(h2.textContent, "Program folders");
  assert.strictEqual(sec.getAttribute("aria-label"), "Program folders");
  assert.strictEqual(h2.children[0].getAttribute("data-icon"), "folder");
  assert.strictEqual(sec.children[0].children[1].textContent, "3");
  const empty = page({ api: libApi({}, { entries: [] }).api });
  await empty.lex("loadLibrary")();
  assert.strictEqual(section(empty, "folders"), undefined);
  assert.strictEqual(section(empty, "none").querySelector("b").textContent, "Skills, plugins and program folders");
});

test("the folder table's head is Name, Folder, Programs, On in and an unnamed actions column", async () => {
  const p = page({ api: libApi().api });
  await p.lex("loadLibrary")();
  const table = section(p, "folders").children[1];
  assert.strictEqual(table.children[0].children.length, 5);
  const ths = table.querySelectorAll("th");
  assert.deepStrictEqual(ths.map((t) => t.own), ["Name", "Folder", "Programs", "On in", ""]);
  assert.strictEqual(ths[4].textContent, "Actions");
});

test("a folder row: name and path in mono, a long path cut in the middle with the whole one as title, the count, On in, Remove only", async () => {
  const p = page({ api: libApi().api });
  await p.lex("loadLibrary")();
  const [a, b, c] = rows(section(p, "folders"));
  assert.deepStrictEqual(a.children.slice(0, 4).map((td) => td.textContent), ["ops-scripts", "/home/user/ops/bin", "8 programs", "infra-prod"]);
  assert.ok(classes(a.children[0].children[0]).includes("mono") && classes(a.children[1].children[0]).includes("mono"));
  assert.strictEqual(a.children[1].title, "/home/user/ops/bin");
  const long = "/home/user/work/platform/release-engineering/tools/bin";
  const cut = b.children[1].textContent;
  assert.strictEqual(cut.length, 30);
  assert.ok(cut.includes("\u2026") && long.startsWith(cut.split("\u2026")[0]) && long.endsWith(cut.split("\u2026")[1]), cut);
  assert.strictEqual(b.children[1].title, long);
  assert.strictEqual(b.children[2].textContent, "1 program");
  assert.strictEqual(b.children[3].textContent, "no project");
  assert.ok(classes(b.children[3]).includes("muted"));
  assert.strictEqual(c.children[2].textContent, "Folder not found");
  assert.ok(classes(c.children[2]).includes("libf-gone"));
  assert.ok(!classes(a.children[2]).includes("libf-gone"));
  for (const tr of [a, b, c]) {
    assert.deepStrictEqual(tr.children[4].querySelectorAll("button").map((x) => x.textContent), ["Remove…"]);
    assert.strictEqual(tr.querySelector("span.chip"), null);
  }
});

test("the folder row draws what libRowsFor says, not its own idea of the cells", async () => {
  const p = page({ api: libApi().api });
  p.box.libRowsFor = (entries, kind) => kind === "folder" ? [{ name: "n-x", path: "/p-x", programs: "P", programsGone: false, on: "O", onMuted: true, actions: ["remove"] }] : [];
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(rows(section(p, "folders"))[0].children.slice(0, 4).map((td) => td.textContent), ["n-x", "/p-x", "P", "O"]);
});

test("Remove… on a folder row asks the usual dialog and deletes the folder entry", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  rows(section(p, "folders"))[0].children[4].querySelector("button").onclick();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.opts.title, "Remove ops-scripts from the library?");
  answer(ask, "confirm");
  for (let i = 0; i < 10; i++) await tick();
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "DELETE").map((c) => c[0]), ["/api/library/entries/folder/ops-scripts"]);
});

test("libCount and libReachValue take folders as an optional fourth argument", () => {
  const p = page();
  assert.strictEqual(p.run("libCount(0, 0, 0, 1)"), "library: 1 folder");
  assert.strictEqual(p.run("libCount(1, 0, 1, ['a', 'b'])"), "library: 1 MCP server, 1 plugin, 2 folders");
  assert.strictEqual(p.run("libCount(1, 2)"), "library: 1 MCP server, 2 skills");
  assert.strictEqual(p.run("libReachValue(['grafana'], [], [], ['ops-scripts', 'release-tools'])"), "MCP grafana · Folders ops-scripts, release-tools");
  assert.strictEqual(p.run("libReachValue(['grafana'], [])"), "MCP grafana");
});

// ---------------------------------------------------------------------------------------------------------------------------
// macOS: a folder the box VM cannot see.

const vmApi = (state) => libApi({
  "GET /api/vm-folders/check?path=%2Fhome%2Fuser%2Fops%2Fbin": { state, folder: "/home/user/ops/bin" },
}, { entries: [FOLDERS[0]] });

test("off a Mac a row asks nothing about the VM", async () => {
  const L = vmApi("not_shared");
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  assert.deepStrictEqual(L.calls.map((c) => c[0]), ["/api/library"]);
  assert.strictEqual(section(p, "folders").querySelector("p.vmrp-line"), null);
});

test("on a Mac a not shared folder says so under the path, without repeating the path, with Share this folder… read only", async () => {
  const p = page({ api: vmApi("not_shared").api, vmFoldersOn: true });
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  const cell = rows(section(p, "folders"))[0].children[1];
  const line = cell.querySelector("p.vmrp-line");
  assert.strictEqual(line.children[0].textContent, "Not shared with the box VM, so a box can't read it.");
  assert.deepStrictEqual(p.box.links, [{ label: "Share this folder…", state: "vmfolder", ctx: { path: "/home/user/ops/bin", from: "library", mode: "ro" }, inAsk: false }]);
});

test("a pending folder says it is not applied yet and links to Open VM folders; a shared one says nothing", async () => {
  const p = page({ api: vmApi("pending").api, vmFoldersOn: true });
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  const line = section(p, "folders").querySelector("p.vmrp-line");
  assert.strictEqual(line.children[0].textContent, "Added to the box VM folders but not applied yet, so a box can't read it.");
  assert.deepStrictEqual(p.box.links, [{ label: "Open VM folders", state: "vmfolder", ctx: { path: "", from: "library" }, inAsk: false }]);
  const shared = page({ api: vmApi("shared").api, vmFoldersOn: true });
  await shared.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  assert.strictEqual(section(shared, "folders").querySelector("p.vmrp-line"), null);
});

// The tab is shown again after the user shared the folder (a terminal, Settings > VM folders): the VM's old answer is not kept.
test("on a Mac each load of the tab asks the VM again", async () => {
  const L = libApi({
    "GET /api/vm-folders/check?path=%2Fhome%2Fuser%2Fops%2Fbin": [
      { state: "not_shared", folder: "/home/user/ops/bin" }, { state: "shared", folder: "/home/user/ops/bin" },
    ],
  }, { entries: [FOLDERS[0]] });
  const p = page({ api: L.api, vmFoldersOn: true });
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  assert.ok(section(p, "folders").querySelector("p.vmrp-line"));
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  assert.strictEqual(L.calls.filter((c) => c[0].startsWith("/api/vm-folders/check")).length, 2);
  assert.strictEqual(section(p, "folders").querySelector("p.vmrp-line"), null);
});

// "Share this folder…" on a folder that is not there would list a path with nothing behind it.
test("on a Mac a folder that is gone asks nothing about the VM and offers no share", async () => {
  const gone = FOLDERS[2];
  const L = libApi({ ["GET /api/vm-folders/check?path=" + encodeURIComponent(gone.path)]: { state: "not_shared", folder: gone.path } }, { entries: [gone] });
  const p = page({ api: L.api, vmFoldersOn: true });
  await p.lex("loadLibrary")();
  for (let i = 0; i < 5; i++) await tick();
  assert.deepStrictEqual(L.calls.map((c) => c[0]), ["/api/library"]);
  const tr = rows(section(p, "folders"))[0];
  assert.strictEqual(tr.children[2].textContent, "Folder not found");
  assert.strictEqual(tr.children[1].querySelector("p.vmrp-line"), null);
  assert.deepStrictEqual(p.box.links, []);
});

// The same three under node's require, where librarymodel.js takes a folder's words from libraryfolders.js.
test("under require, libCount, libReachValue and libRowsFor word a folder as the page does", () => {
  const M = require("../static/librarymodel.js");
  assert.strictEqual(M.libCount(1, 0, 0, ["a", "b"]), "library: 1 MCP server, 2 folders");
  assert.strictEqual(M.libReachValue([], [], [], ["ops-scripts"]), "Folders ops-scripts");
  assert.deepStrictEqual(M.libRowsFor([FOLDERS[0], FOLDERS[2]], "folder").map((r) => [r.name, r.path, r.programs, r.programsGone]), [
    ["ops-scripts", "/home/user/ops/bin", "8 programs", false],
    ["old-wrappers", "/home/user/scripts/wrappers", "Folder not found", true],
  ]);
});

// ---------------------------------------------------------------------------------------------------------------------------
// The add flow.

test("step 1's help line ends with the sentence about a folder", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpAddStart")();
  const ask = await asks(p, 1);
  const kids = ask.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(ask.input) + 1].textContent, "A git repository that holds skills or Claude Code plugins, the address of an MCP server, or a download of a program for Linux. Or the full path of a folder on this machine that holds your own programs.");
  answer(ask, "cancel");
  await flow;
});

test("a folder answer goes to the folder step 2: title, note, the Name field filled, cancel adds nothing", async () => {
  const { L, p, flow, ask } = await toStep2(CHECK);
  const o = ask.opts;
  assert.strictEqual(o.title, "Add this folder to the library?");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.input, true);
  assert.strictEqual(o.label, "Name");
  assert.strictEqual(o.value, "ops-scripts");
  assert.strictEqual(o.confirmLabel, "Add to library");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.deepStrictEqual(plain(o.notes), [["Boxes read this folder as it is on this machine. A change you make here reaches running sessions at once. A box cannot change it."]]);
  const g = grid(ask);
  assert.deepStrictEqual(Object.keys(g), ["Kind", "Folder", "Programs", "Files that look like secrets"]);
  assert.strictEqual(g.Kind.textContent, "Program folder");
  assert.strictEqual(g.Folder.textContent, "/home/user/ops/bin");
  assert.strictEqual(g.Folder.querySelector("p.vmrp-line"), null);
  answer(ask, "cancel");
  await flow;
  assert.strictEqual(L.calls.length, 1);
  assert.strictEqual(p.box.asks.length, 2);
});

test("Programs: the count, the amber lines, then the muted lines and the links", async () => {
  const { flow, ask } = await toStep2(CHECK);
  assert.deepStrictEqual(lines(grid(ask).Programs), [
    ["4 programs", ""],
    ["cost-report.rb needs ruby, which the box does not have", "amber"],
    ["notify: will not run in a box", "amber"],
    ["jq: the box's own jq is used", "muted"],
    ["tf links to /usr/local/bin/terraform; in a box it leads to the box's own /usr/local/bin/terraform", "muted"],
    ["k links to kubectl-1.30", "muted"],
  ]);
  answer(ask, "cancel");
  await flow;
});

test("the two sentences 3b shows too come from libfNeedsLine and libfBoxOwnLine", async () => {
  const p = page();
  assert.strictEqual(p.run("libfNeedsLine('a.rb', 'ruby')"), "a.rb needs ruby, which the box does not have");
  assert.strictEqual(p.run("libfBoxOwnLine('jq')"), "jq: the box's own jq is used");
  p.box.libfNeedsLine = (program, what) => "N " + program + " " + what;
  p.box.libfBoxOwnLine = (program) => "O " + program;
  const values = p.lex("libfProgramsValue")(CHECK.folder).children.map((n) => n.textContent);
  assert.ok(values.includes("N cost-report.rb ruby") && values.includes("O jq"), JSON.stringify(values));
});

test("no programs reads none; a failed probe and a partial listing each say one muted line", async () => {
  const bare = await toStep2(BARE);
  assert.deepStrictEqual(lines(grid(bare.ask).Programs), [["none", ""]]);
  assert.deepStrictEqual(Object.keys(grid(bare.ask)), ["Kind", "Folder", "Programs"], "no secrets row without secrets");
  answer(bare.ask, "cancel");
  await bare.flow;
  const t = await toStep2(checkWith({ programs: [{ name: "x" }], links: [], probe_failed: true, partial: true }));
  assert.deepStrictEqual(lines(grid(t.ask).Programs), [
    ["1 program", ""],
    ["CuliBox could not check which programs the box has.", "muted"],
    ["CuliBox did not list everything in this folder.", "muted"],
  ]);
  answer(t.ask, "cancel");
  await t.flow;
});

test("secrets: each file with View, then the amber sentence; a partial search says so even with no file found", async () => {
  const t = await toStep2(CHECK);
  const cell = grid(t.ask)["Files that look like secrets"];
  assert.deepStrictEqual(lines(cell), [["deploy.envView", ""], ["lib/registry-login.shView", ""], ["The agent will be able to read these.", "amber"]]);
  assert.deepStrictEqual(cell.querySelectorAll("button.link").map((b) => b.getAttribute("aria-label")), ["View deploy.env", "View lib/registry-login.sh"]);
  answer(t.ask, "cancel");
  await t.flow;
  const part = await toStep2(checkWith({ secrets: [], secrets_partial: true }));
  assert.deepStrictEqual(lines(grid(part.ask)["Files that look like secrets"]), [["CuliBox did not search every file for secrets.", "muted"]]);
  answer(part.ask, "cancel");
  await part.flow;
});

test("View closes step 2, shows the file from the check, and comes back with the typed name", async () => {
  const { p, flow, ask } = await toStep2(CHECK);
  ask.input.value = "my-ops";
  grid(ask)["Files that look like secrets"].querySelectorAll("button.link")[1].onclick();
  const file = await asks(p, 3);
  assert.deepStrictEqual(p.box.fetched, ["/api/library/check/f1/file?path=lib%2Fregistry-login.sh"]);
  assert.strictEqual(file.opts.cls, "lib-file");
  assert.strictEqual(file.opts.extra[0].textContent, "lib/registry-login.sh");
  assert.strictEqual(file.opts.extra[1].textContent, "file text");
  answer(file, "confirm");
  const again = await asks(p, 4);
  assert.strictEqual(again.opts.title, "Add this folder to the library?");
  assert.strictEqual(again.opts.value, "my-ops");
  answer(again, "cancel");
  await flow;
});

test("Add posts the check and the name, with the pending line, and reads the list again", async () => {
  const { L, p, flow, ask } = await toStep2(CHECK);
  answer(ask, "confirm", "  ops  ");
  await flow;
  assert.deepStrictEqual(L.calls.map((c) => c.slice(0, 2)), [["/api/library/check", "POST"], ["/api/library/add", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(L.calls[1][2], { check: "f1", name: "ops" });
  assert.deepStrictEqual(p.box.pendings.map((x) => x.label), ["Checking…", "Checking…"]);
});

test("Add is off while the name is empty", async () => {
  const { flow, ask } = await toStep2(checkWith({ name: "" }));
  ask.input.value = "";
  ask.input.oninput();
  assert.strictEqual(ask.ok.disabled, true);
  answer(ask, "cancel");
  await flow;
});

test("each 409 or 422 refusal keeps step 2 open with the server's words and the typed name", async () => {
  for (const [code, status] of [
    ["name_taken", 409], ["name_reserved", 409], ["bad_name", 409], ["folder_path", 422], ["folder_file", 422], ["folder_unsafe", 422],
    ["folder_writable", 422], ["folder_same", 422], ["folder_overlap", 422], ["too_many", 422],
  ]) {
    const { p, flow, ask } = await toStep2(CHECK, { "POST /api/library/add": refusal("words of " + code, code, status) });
    answer(ask, "confirm", "taken");
    const again = await asks(p, 3);
    assert.strictEqual(again.opts.title, "Add this folder to the library?", code);
    assert.strictEqual(again.opts.value, "taken", code);
    const err = again.opts.extra[1];
    assert.strictEqual(err.textContent, "words of " + code);
    assert.strictEqual(err.className, "lib-help err");
    answer(again, "cancel");
    await flow;
  }
});

// The server keeps the check after such a refusal: the next press is the same check under the new name, not a second look.
test("a second Add after a refusal posts the same check with the new name", async () => {
  const { L, p, flow, ask } = await toStep2(CHECK, { "POST /api/library/add": [refusal("That name is taken.", "name_taken", 409), { added: [] }] });
  answer(ask, "confirm", "taken");
  answer(await asks(p, 3), "confirm", "ops-two");
  await flow;
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "POST"), [
    ["/api/library/check", "POST", { address: "/home/user/ops/bin" }],
    ["/api/library/add", "POST", { check: "f1", name: "taken" }],
    ["/api/library/add", "POST", { check: "f1", name: "ops-two" }],
  ]);
});

test("another add error goes back to step 1 with its words and the typed path", async () => {
  const { p, flow, ask } = await toStep2(CHECK, { "POST /api/library/add": refusal("This check expired.", "check_gone", 404) });
  answer(ask, "confirm");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  assert.strictEqual(again.opts.value, "/home/user/ops/bin");
  answer(again, "cancel");
  await flow;
});

test("a folder answer with no folder in it is a bad answer in step 1", async () => {
  const L = libApi({ "POST /api/library/check": { check: "f", kind: "folder" } });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "/x");
  const again = await asks(p, 2);
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, "CuliBox could not read the answer to this check. Try again.");
  answer(again, "cancel");
  await flow;
});

test("step 2 of a folder the VM cannot see says so under the path, and its link closes the dialog first", async () => {
  for (const [state, text, label] of [
    ["not_shared", "Not shared with the box VM, so a box can't read it.", "Share this folder…"],
    ["pending", "Added to the box VM folders but not applied yet, so a box can't read it.", "Open VM folders"],
  ]) {
    const L = libApi({ "POST /api/library/check": checkWith({ not_shared: { state } }) });
    const p = page({ api: L.api, vmFoldersOn: true });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "/home/user/ops/bin");
    const ask = await asks(p, 2);
    const line = grid(ask).Folder.querySelector("p.vmrp-line");
    assert.strictEqual(line.children[0].textContent, text);
    assert.deepStrictEqual(p.box.links.map((l) => [l.label, l.inAsk]), [[label, true]]);
    answer(ask, "cancel");
    await flow;
  }
});

test("characters that hide or turn text are drawn as markers, in the table and in step 2", async () => {
  const bad = "a\u202Eb\u0007";
  const shown = "a\u27E6U+202E\u27E7b\u27E6U+0007\u27E7";
  const p = page({ api: libApi({}, { entries: [folder("x", "/srv/" + bad, 1, [])] }).api });
  await p.lex("loadLibrary")();
  assert.strictEqual(rows(section(p, "folders"))[0].children[1].title, "/srv/" + shown);
  const t = await toStep2(checkWith({
    path: "/srv/" + bad, programs: [{ name: bad, box_has: true }], links: [{ name: bad, target: bad, outside: false }], secrets: [{ path: bad }],
  }));
  const text = t.ask.opts.extra[0].textContent;
  assert.ok(!text.includes("\u202E") && !text.includes("\u0007"), JSON.stringify(text));
  assert.ok(text.includes("/srv/" + shown) && text.includes(shown + " links to " + shown));
  answer(t.ask, "cancel");
  await t.flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// The way in from "Add from this machine…".

test("both 'Add from this machine…' dialogs end with the way to the folder step, which opens step 1 and posts nothing", async () => {
  for (const [name, list] of [["with rows", { skills: [{ name: "handover" }] }], ["nothing to copy", {}]]) {
    const L = libApi({ "GET /api/library/host": list });
    const p = page({ api: L.api });
    const flow = p.lex("libhAddStart")();
    const ask = await asks(p, 1);
    const root = p.doc.createElement("div");
    for (const n of ask.opts.extra) root.appendChild(n);
    const heads = root.querySelectorAll("p.libh-grp");
    assert.strictEqual(heads[heads.length - 1].textContent, "Program folders", name);
    const link = root.querySelectorAll("button.link")[0];
    assert.strictEqual(link.textContent, "Add a folder by its path…", name);
    assert.strictEqual(link.type, "button");
    link.onclick();
    const step1 = await asks(p, 2);
    assert.strictEqual(step1.opts.title, "Add from somewhere else", name);
    assert.strictEqual(step1.opts.value, undefined, name);
    assert.deepStrictEqual(L.calls, [["/api/library/host", "GET", undefined]], name);
    answer(step1, "cancel");
    await flow;
    // The flag both flows share is free again.
    const next = p.lex("libpAddStart")();
    answer(await asks(p, 3), "cancel");
    await next;
  }
});

// ---------------------------------------------------------------------------------------------------------------------------
// The page line, the CSS, the source.

test("the Library page line names programs", () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  assert.strictEqual(settingsHeadSpec("library", {}).desc, "MCP servers, skills, plugins and programs for your agent. Each project turns on the ones it needs. On Host, only skills load.");
});

test("desktop.css: the folder table's columns are 19 / 35 / 15 / 17 / 14 %, Folder and Programs wrap, a gone folder is amber", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const S = '#page-host > #settings-modal.as-page #library section[data-group="folders"] .ctab ';
  const body = (sel) => {
    let out = "";
    for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) if (m[1].split(",").map((s) => s.trim()).includes(sel)) out += m[2];
    return out;
  };
  ["19%", "35%", "15%", "17%", "14%"].forEach((w, i) => assert.ok(body(S + "col:nth-child(" + (i + 1) + ")").includes("width: " + w + ";"), "column " + (i + 1)));
  for (const n of [2, 3]) assert.ok(body(S + "td:nth-child(" + n + ")").includes("white-space: normal;"), "column " + n + " wraps");
  assert.ok(body(S + "tbody.crow td.libf-gone").includes("color: var(--amber)"));
});

test("libraryfolders.js takes no array method on querySelectorAll and no fake-DOM .parent", () => {
  const src = read("libraryfolders.js");
  assert.doesNotMatch(src, /querySelectorAll/);
  assert.doesNotMatch(src, /\.parent\b(?!Node|Element)/);
});
