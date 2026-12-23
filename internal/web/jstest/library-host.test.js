"use strict";
// Library slice 2 Part B, Task B4 (desktop): "Add from this machine…" (libraryhost.js, with the pieces it changes in librarypage.js,
// libraryplugins.js, librarymodel.js, settingshead.js and desktop.css). The page's scripts run in one vm context with NO require, as the
// browser runs them. The fixtures use the field names Go sends (internal/library/service_host.go, internal/web/library_host_api.go).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text, EvNode } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// ---------------------------------------------------------------------------------------------------------------------------
// The page: the Library tab's nodes, the ask dialog as far as the flows touch it, and the scripts in one shared global scope.

const VIEW = { entries: [] };

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new EvNode(t, doc);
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
    asks: [], pendings: [], calls: [],
    askDialog: (opts) => new Promise((resolve) => {
      askInput.value = opts.input ? (opts.value || "") : ""; askInput.oninput = null; askOk.disabled = false; askOk.textContent = opts.confirmLabel || "OK";
      modal.open = true;
      const a = { opts, resolve: (v) => { modal.open = false; current = null; resolve(v); }, input: askInput, ok: askOk };
      current = a; box.asks.push(a);
    }),
    withPending: (el, label, fn) => { box.pendings.push({ el, label }); return fn(); },
    fetch: async (url) => { box.calls.push(["fetch", url]); return { ok: true, status: 200, text: async () => "text of " + url, json: async () => ({}) }; },
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON, Date, Set,
    pendingRegion: () => () => {},
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  // index.html's order for the files that matter here.
  for (const f of ["kitmenu.js", "libraryfolders.js", "librarytools.js", "librarypage.js", "libraryupdates.js", "libraryplugins.js", "libraryhost.js", "accessmodel.js", "librarymodel.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, byId, ctx, body: byId["library-body"], lex: (name) => vm.runInContext(name, ctx), run: (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx)) };
}

// An api double that records [path, method, body] and answers per "METHOD path"; an answer may be a function of the body (or an Error to throw).
function libApi(answers) {
  const calls = [];
  const api = async (p, o) => {
    const method = (o && o.method) || "GET";
    const body = o && o.body ? JSON.parse(o.body) : undefined;
    calls.push([p, method, body]);
    let a = answers && answers[method + " " + p];
    if (typeof a === "function") a = a(body);
    if (a instanceof Error) throw a;
    if (a !== undefined) return a;
    if (p === "/api/library/add") return { added: [] };
    return VIEW;
  };
  return { api, calls };
}
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status: status || 422 });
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
function rootOf(p, ask) { const root = p.doc.createElement("div"); for (const n of ask.opts.extra) root.appendChild(n); return root; }
function kvsRows(kvs) {
  const out = [];
  for (let i = 0; i < kvs.children.length; i += 2) {
    const v = kvs.children[i + 1];
    out.push({ label: kvs.children[i].textContent, value: v.textContent.replace(/View$/, ""), warn: classes(v).includes("lib-warn") });
  }
  return out;
}
const hostCalls = (L) => L.calls.filter((c) => c[0] === "/api/library/host/check").map((c) => c[2]);

// ---------------------------------------------------------------------------------------------------------------------------
// Fixtures: what Go sends.

const N1 = "It starts a program on this machine. CuliBox cannot copy those yet.";
const LIST = {
  skills: [
    { name: "handover", taken: false },
    { name: "incident-notes", taken: true },
    { name: "odd-skill", taken: false, reason: "refused_place", reason_text: "It is a link that leaves your home folder." },
  ],
  mcp: [
    { name: "status-page", taken: false, program: false },
    { name: "local-files", taken: false, program: true, reason: "program", reason_text: N1 },
  ],
  plugins: [
    { name: "code-review", taken: false, hooks: true },
    { name: "deploy-tools", taken: true, hooks: true },
    { name: "playground", taken: false, hooks: false },
  ],
};
const SECRET = "scripts/run.sh line 3 looks like a credential (a value shaped like an API token); the box can read and send it";
const digest = "3e8f1a7";
const SKILL_CHECK = {
  check: "h1", kind: "skill", source: "host", path: "~/.claude/skills/handover", where: "this machine · ~/.claude/skills/handover · " + digest, commit: "3e8f1a7" + "0".repeat(57),
  skills: [{ name: "handover", path: "~/.claude/skills/handover", files: 2, lines: 40, instructions: ["SKILL.md"], scripts: ["scripts/run.sh"], extra: [], taken: false }],
  secrets: [SECRET],
};
const MCP_CHECK = { check: "h2", kind: "mcp", url: "https://status.example.test/mcp", host: "status.example.test", name: "status-page" };
const PLUGIN_CHECK = {
  check: "h3", kind: "plugin", source: "host", path: "~/.claude/plugins/cache/m/code-review/1.0.0", where: "this machine · ~/.claude/plugins/cache/m/code-review/1.0.0 · " + digest,
  plugin: {
    name: "code-review", files: 5, lines: 90, skills: [], agents: [], commands: [{ name: "review", path: "commands/review.md", extra: [] }],
    hooks: [{ event: "Stop", type: "command", command: "hooks/stop.sh", path: "hooks/hooks.json", approves: false }],
    mcp: [], lsp: [], programs: [], scripts: [], extra: [], asks: [], runs: true, approves: false, manifest: true, taken: false,
  },
  secrets: [SECRET, "settings.json has a name that looks like a secret; the box can read and send it"],
};
const CHECKS = { skill: SKILL_CHECK, mcp: MCP_CHECK, plugin: PLUGIN_CHECK };
const answers = (extra) => Object.assign({
  "GET /api/library/host": LIST,
  "POST /api/library/host/check": (b) => CHECKS[b.kind],
}, extra || {});

// Open the list, tick the named rows (by "kind:name"), press Next. -> {p, L, flow, list}
async function openList(over, list) {
  const L = libApi(answers(list ? { "GET /api/library/host": list } : null));
  const p = page(Object.assign({ api: L.api }, over || {}));
  const flow = p.lex("libhAddStart")();
  const ask = await asks(p, 1);
  return { p, L, flow, ask };
}
function tickRows(p, ask, which) {
  const root = rootOf(p, ask);
  const boxes = root.querySelectorAll("input");
  const names = root.querySelectorAll("span.pfv-check-t").map((n) => n.textContent);
  for (const w of which) {
    const [kind, name] = w.split(":");
    // the name is unique within the fixture; the kind only documents which group it is in
    const i = names.indexOf(name);
    assert.ok(i >= 0, kind + ":" + name + " is a row");
    boxes[i].checked = true;
    boxes[i].onchange();
  }
}

// ---------------------------------------------------------------------------------------------------------------------------
// The words

test("the Part B words are one constant each, exactly as approved (Q2, Q3, Q4, Q5, N2) and Q1 is its button's label", () => {
  const p = page();
  assert.strictEqual(p.lex("LIBH_TITLE"), "From your own Claude setup on this machine");
  assert.strictEqual(p.lex("LIBH_LEAD"), "This is a copy. A change you make on this machine later does not reach it; add it again to take the change.");
  assert.strictEqual(p.lex("LIBH_NOTHING"), "Nothing here can be copied.");
  assert.strictEqual(p.run('LIB_COPIED("15 Dec 2026")'), "copied 15 Dec 2026");
  assert.strictEqual(p.run('LIB_RUN_TITLE("Add foo to the library?", 2, 3)'), "Add foo to the library? (2 of 3)");
  const { settingsHeadSpec } = require("../static/settingshead.js");
  // Q1 is a row of the head's Add menu (librarypage.js), and a button of its own while a check is held (UI simplify slice E).
  assert.strictEqual(p.lex("LIB_ADD_MACHINE"), "Add from this machine…");
  assert.deepStrictEqual(settingsHeadSpec("library", { libraryFromHost: true, libraryCheck: { label: "Checking…", busy: true } }).more, [{ id: "set-act-library-host", label: "Add from this machine…" }]);
  assert.strictEqual(vm.runInContext("typeof require + typeof module", p.ctx), "undefinedundefined", "the page scripts see no require and no module");
});

test("the second head button is a spec action that runs libhAddStart", () => {
  let started = 0;
  const ctx = vm.createContext({ document: {}, libhAddStart: () => { started++; }, libpAddStart: () => {} });
  new vm.Script(read("settingshead.js"), { filename: "settingshead.js" }).runInContext(ctx);
  vm.runInContext('SETTINGS_HEAD_RUN["set-act-library-host"]()', ctx);
  assert.strictEqual(started, 1);
  assert.ok(vm.runInContext('typeof SETTINGS_HEAD_RUN["set-act-library"]', ctx) === "function");
});

test("the head button is drawn only where the server says host copy is wired (GET /api/library from_host); the head repaints when that changes", async () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  assert.deepStrictEqual(settingsHeadSpec("library", {}).more, [], "no info: no button");
  assert.deepStrictEqual(settingsHeadSpec("library", { libraryFromHost: false }).more, []);
  let view = { entries: [], from_host: true };
  const painted = [];
  const p = page({ api: async () => view, paintSettingsHead: (tab) => painted.push(tab) });
  assert.strictEqual(p.run("libpHostAvailable()"), false, "before the first answer");
  await p.lex("loadLibrary")();
  assert.strictEqual(p.run("libpHostAvailable()"), true);
  assert.deepStrictEqual(painted, ["library"], "the head is painted again once the answer says yes");
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(painted, ["library"], "an answer that changes nothing does not repaint");
  view = { entries: [] }; // the route is not wired
  await p.lex("loadLibrary")();
  assert.strictEqual(p.run("libpHostAvailable()"), false);
  assert.deepStrictEqual(painted, ["library", "library"], "and again when it goes away");
  // paintSettingsHead asks libpHostAvailable by bare name for its info
  const src = read("settingshead.js");
  assert.ok(/libraryFromHost: typeof libpHostAvailable === "function" && libpHostAvailable\(\)/.test(src));
});

// ---------------------------------------------------------------------------------------------------------------------------
// The list model and the dialog

test("libhGroups: skills, MCP servers, plugins in that order, the server's order inside, a group with no row left out", () => {
  const p = page();
  const groups = p.run("libhGroups(" + JSON.stringify(LIST) + ")");
  assert.deepStrictEqual(groups.map((g) => [g.key, g.kind, g.title, g.rows.map((r) => r.name)]), [
    ["skills", "skill", "Skills", ["handover", "incident-notes", "odd-skill"]],
    ["mcp", "mcp", "MCP servers", ["status-page", "local-files"]],
    ["plugins", "plugin", "Plugins", ["code-review", "deploy-tools", "playground"]],
  ]);
  const only = p.run("libhGroups(" + JSON.stringify({ skills: [], mcp: [{ name: "a" }], plugins: [] }) + ")");
  assert.deepStrictEqual(only.map((g) => g.key), ["mcp"]);
});

test("libhRow: taken is P11, a reason is the server's words and beats taken, nothing else is greyed, the chip is a plugin's only", () => {
  const p = page();
  const rows = p.run("libhGroups(" + JSON.stringify(LIST) + ")").flatMap((g) => g.rows);
  const by = Object.fromEntries(rows.map((r) => [r.name, r]));
  assert.deepStrictEqual([by.handover.enabled, by.handover.sub], [true, ""]);
  assert.deepStrictEqual([by["incident-notes"].enabled, by["incident-notes"].sub], [false, "The library already has an entry named incident-notes."]);
  assert.deepStrictEqual([by["odd-skill"].enabled, by["odd-skill"].sub], [false, "It is a link that leaves your home folder."]);
  assert.deepStrictEqual([by["local-files"].enabled, by["local-files"].sub], [false, N1]);
  assert.deepStrictEqual(rows.filter((r) => r.hooks).map((r) => r.name), ["code-review", "deploy-tools"]);
  const both = p.run("libhGroups(" + JSON.stringify({ skills: [{ name: "x", taken: true, reason: "duplicate", reason_text: "Another item on this machine has the same name." }] }) + ")")[0].rows[0];
  assert.deepStrictEqual([both.enabled, both.sub], [false, "Another item on this machine has the same name."]);
  // a skill row never shows the chip even when the server sends hooks
  assert.strictEqual(p.run("libhGroups(" + JSON.stringify({ skills: [{ name: "x", hooks: true }] }) + ")")[0].rows[0].hooks, false);
});

test("libhRow: a server whose address an entry of another name holds names that entry in P11, never the server's own name", () => {
  const p = page();
  const row = p.run("libhGroups(" + JSON.stringify({ mcp: [{ name: "status-page", taken: true, taken_by: "renamed", program: false }] }) + ")")[0].rows[0];
  assert.deepStrictEqual([row.enabled, row.sub], [false, "The library already has an entry named renamed."]);
  const same = p.run("libhGroups(" + JSON.stringify({ mcp: [{ name: "status-page", taken: true, taken_by: "status-page" }] }) + ")")[0].rows[0];
  assert.strictEqual(same.sub, "The library already has an entry named status-page.");
});

test("a skills folder that is refused as a whole is the Skills group's one muted line; with nothing else it is not the empty state", () => {
  const p = page();
  const g = p.run("libhGroups(" + JSON.stringify({ skills: [], skills_reason: "refused_place", skills_reason_text: "It resolves outside your home directory." }) + ")");
  assert.deepStrictEqual(g.map((x) => [x.key, x.rows.length, x.note]), [["skills", 0, "It resolves outside your home directory."]]);
  assert.deepStrictEqual(p.run("libhGroups({})"), []);
  assert.deepStrictEqual(p.run("libhGroups(null)"), []);
});

test("an MCP file or a plugin list that cannot be read is its group's one muted line, the way the skills folder's is", () => {
  const p = page();
  const mcp = "CuliBox could not read ~/.claude.json, so nothing in it is listed.";
  const plug = "CuliBox could not read ~/.claude/plugins/installed_plugins.json, so nothing in it is listed.";
  const g = p.run("libhGroups(" + JSON.stringify({
    skills: [{ name: "deploy" }], mcp: [], plugins: [], mcp_reason: "unreadable", mcp_reason_text: mcp, plugins_reason: "unreadable", plugins_reason_text: plug,
  }) + ")");
  assert.deepStrictEqual(g.map((x) => [x.key, x.rows.length, x.note]), [["skills", 1, ""], ["mcp", 0, mcp], ["plugins", 0, plug]]);
  // With nothing else to show, the notes alone are not the empty state.
  const only = p.run("libhGroups(" + JSON.stringify({ mcp_reason_text: mcp }) + ")");
  assert.deepStrictEqual(only.map((x) => [x.key, x.note]), [["mcp", mcp]]);
});

test("the list dialog: Q2 title, Q4 as the lead outside the scroll area, a heading per group, one tick per row, P7 Next, nothing ticked at first", async () => {
  const { p, flow, ask } = await openList();
  const o = ask.opts;
  assert.strictEqual(o.title, "From your own Claude setup on this machine");
  assert.strictEqual(o.body, "This is a copy. A change you make on this machine later does not reach it; add it again to take the change.");
  assert.strictEqual(o.confirmLabel, "Next");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.focusCancel, true);
  assert.strictEqual(o.extra.length, 1, "the lead is the dialog body, not a node of the scrolling list");
  const root = rootOf(p, ask);
  assert.deepStrictEqual(root.querySelectorAll("p.libh-grp").map((n) => n.textContent), ["Skills", "MCP servers", "Plugins", "Program folders"]);
  const boxes = root.querySelectorAll("input");
  assert.strictEqual(boxes.length, 8, "one tick per row");
  assert.ok(boxes.every((b) => b.type === "checkbox"));
  assert.ok(boxes.every((b) => !b.checked), "nothing is ticked until the user ticks it");
  assert.strictEqual(ask.ok.disabled, true, "Next is off with no tick");
  assert.ok(p.box.pendings.some((x) => x.label === "Loading…" && x.el.id === "set-act-library-host"), "the head button carries the pending line while the list loads");
  answer(ask, "cancel");
  await flow;
});

test("greyed rows: taken rows say P11, a program row says N1, the others say the server's words; they cannot be ticked; hooks plugins carry the has hooks chip", async () => {
  const { p, flow, ask } = await openList();
  const root = rootOf(p, ask);
  const blocks = root.querySelectorAll("div.lib-skill");
  const info = blocks.map((b) => ({
    name: b.querySelector("span.pfv-check-t").textContent,
    off: b.querySelector("input").disabled,
    grey: classes(b.querySelector("label")).includes("lib2-unpickable"),
    d: (b.querySelector("span.pfv-check-d") || { textContent: "" }).textContent,
    chip: (b.querySelector("span.chip") || { textContent: "" }).textContent,
  }));
  assert.deepStrictEqual(info, [
    { name: "handover", off: false, grey: false, d: "", chip: "" },
    { name: "incident-notes", off: true, grey: true, d: "The library already has an entry named incident-notes.", chip: "" },
    { name: "odd-skill", off: true, grey: true, d: "It is a link that leaves your home folder.", chip: "" },
    { name: "status-page", off: false, grey: false, d: "", chip: "" },
    { name: "local-files", off: true, grey: true, d: N1, chip: "" },
    { name: "code-review", off: false, grey: false, d: "", chip: "has hooks" },
    { name: "deploy-tools", off: true, grey: true, d: "The library already has an entry named deploy-tools.", chip: "has hooks" },
    { name: "playground", off: false, grey: false, d: "", chip: "" },
  ]);
  const chip = root.querySelector("span.chip");
  assert.deepStrictEqual(classes(chip), ["chip", "chip-needs", "libh-chip"]);
  answer(ask, "cancel");
  await flow;
});

test("Next turns on with the first tick and off again with the last untick; a name that is both a skill and a plugin ticks on its own row", async () => {
  const twin = { skills: [{ name: "twin" }], plugins: [{ name: "twin" }] };
  const { p, flow, ask } = await openList(null, twin);
  const boxes = rootOf(p, ask).querySelectorAll("input");
  assert.strictEqual(ask.ok.disabled, true);
  boxes[0].checked = true; boxes[0].onchange();
  assert.strictEqual(ask.ok.disabled, false);
  assert.strictEqual(boxes[1].checked, false, "the plugin twin is not ticked by the skill's tick");
  boxes[0].checked = false; boxes[0].onchange();
  assert.strictEqual(ask.ok.disabled, true);
  answer(ask, "cancel");
  await flow;
});

test("nothing copyable at all: Q5 under the Q2 title, one button Back, and nothing is checked", async () => {
  const { p, L, flow, ask } = await openList(null, { skills: [], mcp: [], plugins: [] });
  assert.strictEqual(ask.opts.title, "From your own Claude setup on this machine");
  assert.strictEqual(ask.opts.body, "");
  assert.strictEqual(ask.opts.info, true);
  assert.strictEqual(ask.opts.confirmLabel, "Back");
  assert.strictEqual(rootOf(p, ask).querySelector("p.libh-body").textContent, "Nothing here can be copied.");
  answer(ask, "confirm");
  await flow;
  assert.strictEqual(hostCalls(L).length, 0);
  assert.strictEqual(p.box.asks.length, 1);
});

test("the list that cannot be read says why under the page and opens no dialog; the flag is free again", async () => {
  const L = libApi(answers({ "GET /api/library/host": refusal("not found", "not_found", 404) }));
  const p = page({ api: L.api });
  await p.lex("libhAddStart")();
  assert.strictEqual(p.byId["library-err"].textContent, "not found");
  assert.strictEqual(p.box.asks.length, 0);
  assert.strictEqual(p.lex("libpAdding"), false);
});

// ---------------------------------------------------------------------------------------------------------------------------
// Several ticks: one step 2 each, in list order, checked only when it comes up (R27, N2)

test("three ticks run as three step 2s in list order (skills, MCP servers, plugins), each checked only when it comes up, titled (i of n)", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["plugin:code-review", "skill:handover", "mcp:status-page"]); // ticked in a different order than the list's
  answer(list, "confirm");
  const s1 = await asks(p, 2);
  assert.deepStrictEqual(hostCalls(L), [{ kind: "skill", name: "handover" }], "only the first item is checked while its step 2 is open");
  assert.strictEqual(s1.opts.title, "Add handover to the library? (1 of 3)");
  answer(s1, "confirm");
  const s2 = await asks(p, 3);
  assert.deepStrictEqual(hostCalls(L), [{ kind: "skill", name: "handover" }, { kind: "mcp", name: "status-page" }]);
  assert.strictEqual(s2.opts.title, "Add status-page to the library? (2 of 3)");
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2]), [{ check: "h1", skills: ["handover"] }]);
  answer(s2, "confirm", "status-page");
  const s3 = await asks(p, 4);
  assert.strictEqual(s3.opts.title, "Add code-review to the library? (3 of 3)");
  assert.deepStrictEqual(hostCalls(L).map((b) => b.kind), ["skill", "mcp", "plugin"]);
  answer(s3, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2]), [
    { check: "h1", skills: ["handover"] }, { check: "h2", name: "status-page" }, { check: "h3", plugin: "code-review" },
  ]);
  assert.deepStrictEqual(L.calls.slice(-1)[0].slice(0, 2), ["/api/library", "GET"], "the list is read again once, at the end");
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library" && c[1] === "GET").length, 1);
  assert.strictEqual(p.lex("libpAdding"), false);
});

test("one tick has no (i of n)", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["plugin:code-review"]);
  answer(list, "confirm");
  const s = await asks(p, 2);
  assert.strictEqual(s.opts.title, "Add code-review to the library?");
  answer(s, "cancel");
  await flow;
});

test("with no check held there is only the one Add button, and it carries Checking…", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  delete p.byId["set-act-library-host"];
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["plugin:code-review"]);
  answer(list, "confirm");
  const s = await asks(p, 2);
  assert.deepStrictEqual(p.box.pendings.map((x) => [x.el.id, x.label]), [["set-act-library", "Loading…"], ["set-act-library", "Checking…"]]);
  answer(s, "cancel");
  await flow;
});

test("Cancel in a step 2 stops the run: later items are never checked, what was added stays added, and the list is read again", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover", "mcp:status-page", "plugin:code-review"]);
  answer(list, "confirm");
  answer(await asks(p, 2), "confirm"); // the skill goes in
  const s2 = await asks(p, 3);
  assert.strictEqual(s2.opts.title, "Add status-page to the library? (2 of 3)");
  answer(s2, "cancel");
  await flow;
  assert.strictEqual(p.box.asks.length, 3, "no third step 2");
  assert.deepStrictEqual(hostCalls(L).map((b) => b.kind), ["skill", "mcp"], "the plugin was never checked");
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library/add").length, 1);
  assert.strictEqual(L.calls.filter((c) => c[1] === "DELETE").length, 0, "nothing added is taken back");
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library" && c[1] === "GET").length, 1, "what was added shows in the table");
  assert.strictEqual(p.lex("libpAdding"), false);
});

test("Cancel on the first step 2 adds nothing and reads nothing again", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover", "plugin:code-review"]);
  answer(list, "confirm");
  answer(await asks(p, 2), "cancel");
  await flow;
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library/add").length, 0);
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library" && c[1] === "GET").length, 0);
  assert.strictEqual(hostCalls(L).length, 1);
});

test("a refused check shows its words in that item's step and Next goes on to the next item; the last item's refusal has only Back", async () => {
  const words = "It changed on this machine while CuliBox was copying it. Try again.";
  let n = 0;
  const L = libApi(answers({ "POST /api/library/host/check": (b) => { if (b.kind === "skill") throw refusal(words, "host_changed"); n++; return CHECKS[b.kind]; } }));
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover", "plugin:code-review"]);
  answer(list, "confirm");
  const r1 = await asks(p, 2);
  assert.strictEqual(r1.opts.title, "Add handover to the library? (1 of 2)");
  const helper = r1.opts.extra[0];
  assert.strictEqual(helper.textContent, words);
  assert.ok(classes(helper).includes("err"), "the refusal is in the error tone");
  assert.strictEqual(r1.opts.confirmLabel, "Next");
  assert.strictEqual(r1.opts.cancelLabel, "Cancel");
  assert.ok(!r1.opts.info, "an earlier item has Next and Cancel");
  assert.strictEqual(n, 0, "the next item is not checked while the refusal is on screen");
  answer(r1, "confirm");
  const s2 = await asks(p, 3);
  assert.strictEqual(s2.opts.title, "Add code-review to the library? (2 of 2)");
  assert.strictEqual(n, 1);
  answer(s2, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2]), [{ check: "h3", plugin: "code-review" }]);

  // the last item refused: Back only, and the run ends
  const L2 = libApi(answers({ "POST /api/library/host/check": () => { throw refusal(words, "host_changed"); } }));
  const q = page({ api: L2.api });
  const flow2 = q.lex("libhAddStart")();
  const list2 = await asks(q, 1);
  tickRows(q, list2, ["plugin:code-review"]);
  answer(list2, "confirm");
  const only = await asks(q, 2);
  assert.strictEqual(only.opts.title, "Add code-review to the library?");
  assert.strictEqual(only.opts.confirmLabel, "Back");
  assert.strictEqual(only.opts.info, true);
  answer(only, "confirm");
  await flow2;
  assert.strictEqual(q.box.asks.length, 2);
});

test("Cancel on a refusal stops the run: the items after it are never checked", async () => {
  const words = "Its files hold a web address with a password or token in it.";
  const L = libApi(answers({ "POST /api/library/host/check": (b) => { if (b.kind === "skill") throw refusal(words, "host_credential_url"); return CHECKS[b.kind]; } }));
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover", "mcp:status-page", "plugin:code-review"]);
  answer(list, "confirm");
  answer(await asks(p, 2), "cancel");
  await flow;
  assert.deepStrictEqual(hostCalls(L).map((b) => b.kind), ["skill"]);
  assert.strictEqual(p.box.asks.length, 2);
});

test("an add the server refuses (name_taken, a copy that changed) says so in that item's step and goes on", async () => {
  const words = "The library already has an entry named handover.";
  const L = libApi(answers({ "POST /api/library/add": (b) => { if (b.skills) throw refusal(words, "name_taken", 409); return { added: [] }; } }));
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover", "plugin:code-review"]);
  answer(list, "confirm");
  answer(await asks(p, 2), "confirm"); // Add: refused
  const r = await asks(p, 3);
  assert.strictEqual(r.opts.title, "Add handover to the library? (1 of 2)");
  assert.strictEqual(r.opts.extra[0].textContent, words);
  answer(r, "confirm");
  const s2 = await asks(p, 4);
  assert.strictEqual(s2.opts.title, "Add code-review to the library? (2 of 2)");
  answer(s2, "confirm");
  await flow;
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library" && c[1] === "GET").length, 1, "the plugin was added, so the table is read again");
});

test("a check answer the page cannot read is a refusal in that step (the library's bad-answer words), not a blank dialog", async () => {
  const L = libApi(answers({ "POST /api/library/host/check": () => ({ check: "x", kind: "skill" }) }));
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, ["skill:handover"]);
  answer(list, "confirm");
  const r = await asks(p, 2);
  assert.strictEqual(r.opts.extra[0].textContent, "CuliBox could not read the answer to this check. Try again.");
  answer(r, "confirm");
  await flow;
});

test("one Add flow at a time: Add from this machine does not start while Add from somewhere else is open, nor twice", async () => {
  const L = libApi(answers());
  const p = page({ api: L.api });
  const f1 = p.lex("libhAddStart")();
  const f2 = p.lex("libhAddStart")();
  await f2;
  const ask = await asks(p, 1);
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library/host").length, 1);
  answer(ask, "cancel");
  await f1;
  assert.strictEqual(p.lex("libpAdding"), false);
});

// ---------------------------------------------------------------------------------------------------------------------------
// Step 2 of a copy

async function oneStep(kind, over) {
  const check = Object.assign({}, CHECKS[kind], over || {});
  const L = libApi(answers({ "POST /api/library/host/check": () => check }));
  const p = page({ api: L.api });
  const flow = p.lex("libhAddStart")();
  const list = await asks(p, 1);
  tickRows(p, list, [kind === "skill" ? "skill:handover" : kind === "mcp" ? "mcp:status-page" : "plugin:code-review"]);
  answer(list, "confirm");
  const ask = await asks(p, 2);
  return { p, L, flow, ask };
}

test("a plugin copied from this machine: first line is where (this machine, the folder, the digest), no Updates row, secrets as amber facts", async () => {
  const { p, flow, ask } = await oneStep("plugin");
  const [where, runs, fact1, fact2, kvs] = ask.opts.extra;
  assert.strictEqual(where.className, "lib-where");
  assert.strictEqual(where.textContent, "this machine · ~/.claude/plugins/cache/m/code-review/1.0.0 · 3e8f1a7");
  assert.strictEqual(runs.className, "lib2-runs");
  assert.deepStrictEqual([fact1.className, fact1.textContent], ["lib-secret", SECRET]);
  assert.deepStrictEqual([fact2.className, fact2.textContent], ["lib-secret", "settings.json has a name that looks like a secret; the box can read and send it"]);
  const labels = kvsRows(kvs).map((r) => r.label);
  assert.ok(labels.includes("Kind") && labels.includes("Hooks"));
  assert.ok(!labels.includes("Updates"), "a copy follows nothing");
  assert.strictEqual(ask.opts.confirmLabel, "Add to library");
  answer(ask, "cancel");
  await flow;
});

test("a skill copied from this machine: the same first line, no Updates row, secrets amber; scripts stay amber facts as in the 1a step", async () => {
  const { flow, ask } = await oneStep("skill");
  const [where, fact, kvs] = ask.opts.extra;
  assert.strictEqual(where.textContent, "this machine · ~/.claude/skills/handover · 3e8f1a7");
  assert.deepStrictEqual([fact.className, fact.textContent], ["lib-secret", SECRET]);
  const rows = kvsRows(kvs);
  assert.deepStrictEqual(rows.map((r) => r.label), ["Kind", "Instructions", "Scripts"]);
  assert.strictEqual(rows[2].warn, true);
  answer(ask, "cancel");
  await flow;
});

test("step 2's note: a copy keeps only the second sentence (no update to choose); an address keeps both; skill and plugin alike", async () => {
  const BOTH = "CuliBox keeps this exact version until you choose an update. It starts turned off in every project.";
  const OFF = "It starts turned off in every project.";
  const p0 = page();
  assert.strictEqual(p0.lex("LIB_NOTE_PINNED"), "CuliBox keeps this exact version until you choose an update.");
  assert.strictEqual(p0.lex("LIB_NOTE_OFF"), OFF);
  for (const kind of ["skill", "plugin"]) {
    const host = await oneStep(kind);
    assert.deepStrictEqual(plain(host.ask.opts.notes), [[OFF]], kind + " from this machine");
    answer(host.ask, "cancel");
    await host.flow;
    const git = await oneStep(kind, { source: undefined, follows: { kind: "tag", name: "v1" }, tag: "v1.0.0" });
    assert.deepStrictEqual(plain(git.ask.opts.notes), [[BOTH]], kind + " from an address");
    answer(git.ask, "cancel");
    await git.flow;
  }
});

test("a copy with no secrets draws no fact lines; an address-sourced check still has its Updates row and no facts", async () => {
  const none = await oneStep("plugin", { secrets: undefined });
  assert.deepStrictEqual(plain(none.ask.opts.extra.map((n) => n.className)), ["lib-where", "lib2-runs", "ac-kvs lib-kvs"]);
  answer(none.ask, "cancel");
  await none.flow;
  const git = await oneStep("plugin", { source: undefined, follows: { kind: "tag", name: "v1" }, tag: "v1.0.0", secrets: [SECRET] });
  const labels = kvsRows(git.ask.opts.extra[git.ask.opts.extra.length - 1]).map((r) => r.label);
  assert.ok(labels.includes("Updates"), "the Updates row stays for an address");
  assert.ok(!git.ask.opts.extra.some((n) => n.className === "lib-secret"), "facts are drawn for a copy only");
  answer(git.ask, "cancel");
  await git.flow;
});

test("an MCP server from this machine is 1a's own step 2, its title carries (i of n)", async () => {
  const { flow, ask } = await oneStep("mcp");
  assert.strictEqual(ask.opts.title, "Add status-page to the library?");
  assert.strictEqual(ask.opts.input, true);
  assert.strictEqual(ask.opts.value, "status-page");
  assert.strictEqual(ask.opts.extra[0].textContent, "https://status.example.test/mcp");
  answer(ask, "cancel");
  await flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// The Library table: Q3 in the Version cell, and only that cell wraps (R14)

const HOST_ENTRY = (over) => Object.assign({
  name: "ralph-loop", kind: "plugin", origin: "added", description: "Run Claude in a loop on one task",
  source: { type: "host", path: "~/.claude/plugins/cache/m/ralph-loop/1.0.0" },
  version: { commit: "3e8f1a7" + "0".repeat(57), seen: new Date(2026, 11, 15, 12).toISOString() }, plugin: { hooks: [], manifest: true }, on_in: [],
}, over || {});
const GIT_ENTRY = { name: "cost-report", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/acme/s", path: "skills/cost-report" }, version: { commit: "a1b2c3d4e5f6", seen: new Date(2026, 10, 12, 12).toISOString() }, scripts: 0, extra: [], on_in: [] };

test("libRowVersion: a copy is Q3 with the copy date, wrapping; every other row is as before and does not wrap", () => {
  const p = page();
  const rows = p.run("libRowsFor(" + JSON.stringify([HOST_ENTRY(), HOST_ENTRY({ name: "bare", version: { commit: "c0ffee1c0ffee1" } })]) + ', "plugin")');
  assert.deepStrictEqual([rows[0].version, rows[0].versionMono, rows[0].versionWrap], ["copied 15 Dec 2026", false, true]);
  assert.deepStrictEqual([rows[1].version, rows[1].versionMono, rows[1].versionWrap], ["c0ffee1", true, undefined], "no copy date: the short digest, as any entry with only a commit");
  const git = p.run("libRowsFor(" + JSON.stringify([GIT_ENTRY]) + ', "skill")')[0];
  assert.deepStrictEqual([git.version, git.versionWrap], ["12 Nov 2026", undefined]);
});

test("the Library table: the copied row's Version cell carries class lib-copied (Q3), no other Version cell does", async () => {
  const view = { entries: [GIT_ENTRY, HOST_ENTRY(), HOST_ENTRY({ name: "handover", kind: "skill", plugin: undefined, scripts: 0, extra: [] })] };
  const p = page({ api: async () => view });
  await p.lex("loadLibrary")();
  const secs = p.body.children.filter((n) => n.tag === "section");
  const cell = (sec, i) => sec.querySelectorAll("tbody.crow")[i].children[0].children[2];
  const skills = secs[1];
  assert.strictEqual(cell(skills, 0).textContent, "12 Nov 2026");
  assert.ok(!classes(cell(skills, 0)).includes("lib-copied"));
  assert.strictEqual(cell(skills, 1).textContent, "copied 15 Dec 2026");
  assert.ok(classes(cell(skills, 1)).includes("lib-copied"));
  assert.strictEqual(cell(secs[2], 0).textContent, "copied 15 Dec 2026");
  assert.ok(classes(cell(secs[2], 0)).includes("lib-copied"));
  // the other cells of the copied row carry no such class
  const tr = secs[2].querySelectorAll("tbody.crow")[0].children[0];
  assert.deepStrictEqual(tr.children.map((c) => classes(c).includes("lib-copied")), [false, false, true, false, false]);
});

// specificity of a selector as [ids, classes+attributes+pseudo-classes, elements]; enough for the plain selectors desktop.css uses here
function specificity(sel) {
  const s = sel.replace(/:is\(([^)]*)\)/g, "$1");
  const ids = (s.match(/#[\w-]+/g) || []).length;
  const cls = (s.match(/\.[\w-]+|\[[^\]]*\]|:[a-z-]+(\([^)]*\))?/g) || []).length;
  const el = (s.replace(/#[\w-]+|\.[\w-]+|\[[^\]]*\]|:[a-z-]+(\([^)]*\))?/g, " ").match(/(^|[\s>+~])[a-z][\w-]*/g) || []).length;
  return [ids, cls, el];
}
const heavier = (a, b) => { for (let i = 0; i < 3; i++) if (a[i] !== b[i]) return a[i] > b[i]; return false; };

test("desktop.css: the copied Version cell wraps in the one min-width block, with a selector heavier than the nowrap rule; no other cell is touched (R14)", () => {
  const css = read("desktop.css");
  const rule = /(#page-host[^{}]*td\.lib-copied)\s*\{\s*white-space:\s*normal;\s*\}/.exec(css);
  assert.ok(rule, "the lib-copied rule exists");
  const nowrap = /(#page-host[^{}]*td:nth-child\(3\))\s*\{\s*white-space:\s*nowrap;\s*\}/.exec(css);
  assert.ok(nowrap, "the nowrap rule exists");
  const lastSel = (m) => m[1].split(",").pop().trim(); // the selector list's last member is the one that names the cell
  assert.ok(heavier(specificity(lastSel(rule)), specificity(lastSel(nowrap))), JSON.stringify([specificity(lastSel(rule)), specificity(lastSel(nowrap))]));
  assert.ok(css.indexOf(rule[0]) > css.indexOf("@media (min-width: 701px)"), "it is inside the desktop block");
  assert.strictEqual((css.match(/@media \(min-width: 701px\)/g) || []).length, 1, "the desktop block is the only one");
  assert.strictEqual((css.match(/td\.lib-copied/g) || []).length, 1, "one rule for the class, and not a rule for the whole column");
  assert.ok(!/white-space:\s*normal/.test(nowrap[0]));
});

test("desktop.css holds the list's own rules (group heading, chip gap, amber fact line) inside the desktop block", () => {
  const css = read("desktop.css");
  const start = css.indexOf("@media (min-width: 701px)");
  for (const sel of ["#ask-modal .libh-grp {", "#ask-modal .libh-chip {", "#ask-modal .lib-secret {", "#ask-modal .libh-grp + .lib-skill {"]) {
    assert.ok(css.indexOf(sel) > start, sel + " is in the desktop block");
  }
});

test("index.html loads libraryhost.js once, after libraryplugins.js", () => {
  const scripts = [...read("index.html").matchAll(/<script src="\/([\w-]+\.js)"/g)].map((x) => x[1]);
  assert.strictEqual(scripts.filter((s) => s === "libraryhost.js").length, 1);
  assert.ok(scripts.indexOf("libraryhost.js") > scripts.indexOf("libraryplugins.js"));
});
