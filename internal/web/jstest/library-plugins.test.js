"use strict";
// Library slice 2, Task 9 (desktop): the Plugins table, the add flow's "Which plugin?" and the plugin step 2 (libraryplugins.js, with the
// pieces it changes in librarypage.js, librarymodel.js, libraryupdates.js and settingshead.js). The page's scripts run in one vm context
// with NO require, as the browser runs them. The fixtures use the field names the Go sends (internal/library/service_plugin.go,
// internal/web/library_api.go), which differ from the plan's contract in places (see task-9-report.md).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// ---------------------------------------------------------------------------------------------------------------------------
// The page: the Library tab's nodes, the ask dialog as far as the flows touch it, and the scripts in one shared global scope.

const PLUGINS = [
  {
    name: "deploy-tools", kind: "plugin", origin: "added", description: "Checks a release before it goes out and keeps a deploy log",
    source: { type: "git", repo: "https://github.com/acme/ops-plugins", path: "plugins/deploy-tools", follows: { kind: "tag", name: "v2" } },
    version: { commit: "5d2a9c1e5d2a9c1e5d2a9c1e5d2a9c1e5d2a9c1e", label: "v2.3.0", tag: "v2.3.0" }, scripts: 0, extra: [], on_in: ["infra-prod"],
    plugin: { skills: 2, commands: 1, agents: 0, hooks: ["PostToolUse", "PreToolUse"], approves: true, mcp: [{ name: "ci-status", host: "status.acme.example" }], lsp: 0, programs: [], runs: true, manifest: true },
  },
  {
    name: "pr-notes", kind: "plugin", origin: "added", description: "Write pull request notes from a diff",
    source: { type: "git", repo: "https://github.com/acme/ops-plugins", path: "plugins/pr-notes" },
    version: { commit: "8a41f0c28a41f0c28a41f0c28a41f0c28a41f0c2", seen: "2026-12-09T10:00:00Z" }, scripts: 0, extra: [], on_in: [],
    plugin: { skills: 1, commands: 1, agents: 0, hooks: [], approves: false, mcp: [], lsp: 0, programs: [], runs: false, manifest: true },
  },
  {
    name: "bare-plugin", kind: "plugin", origin: "added", description: "",
    source: { type: "git", repo: "https://github.com/acme/ops-plugins", path: "plugins/bare-plugin" },
    version: { commit: "c0ffee1c0ffee1c0ffee1c0ffee1c0ffee1c0ffe" }, scripts: 0, extra: [], on_in: [],
    plugin: { skills: 0, commands: 0, agents: 0, hooks: [], approves: false, mcp: [], lsp: 0, programs: [], runs: false, manifest: false },
  },
];
const SKILL = { name: "cost-report", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/acme/s", path: "skills/cost-report" }, version: { commit: "a1b2c3d4e5f6" }, scripts: 0, extra: [], on_in: [] };
const MCP = { name: "grafana", kind: "mcp", origin: "shipped", description: "Dashboards", source: { type: "image" }, version: { label: "2.3.0" }, scripts: 0, extra: [], on_in: [] };
const VIEW = { entries: [MCP, SKILL, ...PLUGINS], host: { skills: 1, mcp: 1 } };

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
  const addBtn = doc.createElement("button"); addBtn.id = "set-act-library"; byId["set-act-library"] = addBtn;
  doc.getElementById = (id) => byId[id] || null;
  let current = null;
  // close("cancel") is what libpCloseAsk does (a View, or the Check this address button, leaves the dialog this way).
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
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON, Date,
    pendingRegion: () => () => {},
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  // index.html's order for the files that matter here: librarypage, libraryupdates, libraryplugins, ..., accessmodel, librarymodel.
  for (const f of ["libraryfolders.js", "librarytools.js", "librarypage.js", "libraryupdates.js", "libraryplugins.js", "accessmodel.js", "librarymodel.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, byId, body: byId["library-body"], lex: (name) => vm.runInContext(name, ctx), run: (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx)) };
}

// An api double that records [path, method, body] and answers per "METHOD path"; the check answers may be a function of the body.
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
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status: status || 400 });
const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const tick = () => new Promise((r) => setImmediate(r));
const last = (p) => p.box.asks[p.box.asks.length - 1];
async function asks(p, n) { for (let i = 0; i < 20 && p.box.asks.length < n; i++) await tick(); assert.strictEqual(p.box.asks.length, n); return last(p); }
function answer(ask, outcome, value) {
  if (value !== undefined) ask.input.value = value;
  ask.ok.disabled = false;
  ask.resolve({ outcome, value: ask.input.value });
}
const plain = (v) => JSON.parse(JSON.stringify(v));
// A dialog's extra nodes under one root, so the fake DOM's querySelectorAll can walk them.
function rootOf(p, ask) { const root = p.doc.createElement("div"); for (const n of ask.opts.extra) root.appendChild(n); return root; }
// The step 2 rows as the user reads them: label, the value's text, amber, and the View button.
function kvsRows(kvs) {
  const out = [];
  for (let i = 0; i < kvs.children.length; i += 2) {
    const v = kvs.children[i + 1];
    out.push({ label: kvs.children[i].textContent, value: v.textContent.replace(/View$/, ""), warn: classes(v).includes("lib-warn"), view: v.querySelector("button.link"), cell: v });
  }
  return out;
}

// ---------------------------------------------------------------------------------------------------------------------------
// Fixtures: the answers the Go sends.

const MARKET = {
  kind: "marketplace", where: "github.com/acme/ops-plugins · 4e1f9c2", marketplace: "acme-plugins", skills: 3,
  plugins: [
    { name: "incident-timeline", description: "Builds a timeline of an incident from your logs and chat", ok: true, taken: false },
    { name: "style-guide", description: "Checks writing against your team's style guide", ok: true, taken: false },
    { name: "deploy-tools", description: "Checks a release", ok: true, taken: true },
    { name: "cost-lens", description: "Explains where the cloud bill went", ok: false, reason: "It lives in another repository. To add it, use this address: https://github.com/acme/cost-lens", address: "https://github.com/acme/cost-lens", taken: false },
    { name: "far-away", ok: false, reason: "It lives in another repository.", taken: false },
    { name: "terraform-pack", description: "Terraform review", ok: false, reason: "Its marketplace adds parts to it that CuliBox does not copy yet.", taken: false },
    { name: "Bad Name", ok: false, reason: "Its name is not one CuliBox can use.", taken: false },
    { name: "odd-source", ok: false, reason: "CuliBox cannot read where this plugin is kept.", taken: false },
  ],
};
const FULL = {
  check: "c9", kind: "plugin", where: "github.com/acme/ops-plugins · plugins/incident-timeline · 4e1f9c2", commit: "4e1f9c2aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", tag: "v1.4.2", follows: { kind: "tag", name: "v1" },
  plugin: {
    name: "incident-timeline", description: "Builds a timeline", files: 12, lines: 400,
    skills: [{ name: "incident-summary", path: "skills/incident-summary/SKILL.md", extra: ["allowed_tools"] }, { name: "timeline-builder", path: "skills/timeline-builder/SKILL.md", extra: [] }],
    commands: [{ name: "incident", path: "commands/incident.md", extra: ["model"] }],
    agents: [{ name: "log-reader", path: "agents/log-reader.md", extra: ["tools"] }],
    hooks: [
      { event: "PreToolUse", type: "command", command: "scripts/guard.sh", path: "hooks/hooks.json", approves: true },
      { event: "PostToolUse", type: "command", command: "scripts/notify.sh", path: "hooks/hooks.json", approves: false },
      { event: "SessionStart", type: "prompt", path: ".claude-plugin/plugin.json", approves: false },
      { event: "header", type: "header", path: "skills/incident-summary/SKILL.md", approves: true },
    ],
    mcp: [
      { name: "incident-db", type: "http", host: "db.acme.example" },
      { name: "status-feed", type: "http", host: "feed.acme.example", left_out: "uses http; a box connects over https only" },
      { name: "local-tool", type: "stdio", command: "node server.js" },
    ],
    lsp: [{ name: "ts", command: "typescript-language-server --stdio" }],
    programs: [
      { kind: "monitor", path: "monitors/monitors.json", command: "tail -f .incident/live.log" },
      { kind: "bin", path: "bin/incident-cli" },
      { kind: "workflow", path: "workflows/postmortem.js" },
      { kind: "module", path: "hooksModule" },
      { kind: "binaries", path: "binaries", command: "tool" },
    ],
    scripts: ["scripts/guard.sh", "scripts/notify.sh"], extra: ["privacyPolicyUrl", "themes/"], asks: ["api_base", "incident_token"],
    runs: true, approves: true, manifest: true, taken: false,
  },
};
const PLAIN = {
  check: "c8", kind: "plugin", where: "github.com/acme/ops-plugins · plugins/style-guide · 4e1f9c2", commit: "4e1f9c2aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", tag: "v1.1.0", follows: { kind: "tag", name: "v1" },
  plugin: {
    name: "style-guide", files: 3, lines: 40,
    skills: [{ name: "style-check", path: "skills/style-check/SKILL.md", extra: [] }], commands: [{ name: "style", path: "commands/style.md", extra: [] }], agents: [],
    hooks: [], mcp: [], lsp: [], programs: [], scripts: [], extra: [], asks: [], runs: false, approves: false, manifest: false, taken: false,
  },
};
const SKILL_CHECK = {
  check: "c1", kind: "skill", where: "github.com/acme/ops-plugins · 4e1f9c2", commit: "4e1f9c2aaaa",
  skills: [{ name: "incident-notes", path: "skills/incident-notes", files: 2, lines: 84, instructions: ["SKILL.md"], scripts: [], extra: [], taken: false }],
};

// ---------------------------------------------------------------------------------------------------------------------------
// The Plugins table (L1) and the model behind it.

test("LIB_GROUPS gains Plugins as the third table: the plug glyph, kind plugin", () => {
  const p = page();
  assert.deepStrictEqual(plain(p.lex("LIB_GROUPS")), [
    { key: "mcp", title: "MCP servers", glyph: "server", kind: "mcp" },
    { key: "skills", title: "Skills", glyph: "puzzle", kind: "skill" },
    { key: "plugins", title: "Plugins", glyph: "plug", kind: "plugin" },
    { key: "folders", title: "Program folders", glyph: "folder", kind: "folder" },
    { key: "tools", title: "Tools", glyph: "wrench", kind: "tool" },
  ]);
});

test("libRowsFor gives a plugin row P2 first in the sub-line, the has hooks chip, and View and Remove actions", () => {
  const p = page();
  const rows = p.run("libRowsFor(" + JSON.stringify(PLUGINS) + ', "plugin")');
  assert.deepStrictEqual(rows.map((r) => [r.name, r.sub, r.subMono, r.chip, r.actions, r.from]), [
    ["deploy-tools", "Claude Code plugin · Checks a release before it goes out and keeps a deploy log", false, "has hooks", ["view", "remove"], "Added by you"],
    ["pr-notes", "Claude Code plugin · Write pull request notes from a diff", false, "", ["view", "remove"], "Added by you"],
    // no description: where it lives follows P2
    // and no plugin.json (the file is optional): nothing to View, only Remove
    ["bare-plugin", "Claude Code plugin · github.com/acme/ops-plugins", false, "", ["remove"], "Added by you"],
  ]);
  // The Version cell is 1c's libRowVersion: the tag, else the date first seen.
  assert.deepStrictEqual(rows.map((r) => r.version), ["v2.3.0", "9 Dec 2026", "c0ffee1"]);
  assert.deepStrictEqual(rows.map((r) => [r.on, r.onMuted]), [["infra-prod", false], ["no project", true], ["no project", true]]);
});

test("a skill and an MCP row are unchanged by the plugin branch (the same sub-lines and actions)", () => {
  const p = page();
  const skill = p.run("libRowsFor(" + JSON.stringify([SKILL]) + ', "skill")')[0];
  assert.strictEqual(skill.sub, "github.com/acme/s");
  assert.deepStrictEqual(skill.actions, ["view", "remove"]);
  const mcp = p.run("libRowsFor(" + JSON.stringify([MCP]) + ', "mcp")')[0];
  assert.strictEqual(mcp.sub, "Dashboards");
  assert.deepStrictEqual(mcp.actions, []);
});

test("loadLibrary draws Plugins as the third section with its glyph, count and rows (name, sub-line with the chip, From, Version, On in, View, Remove...)", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  const secs = p.body.children.filter((n) => n.tag === "section");
  assert.deepStrictEqual(secs.map((s) => s.getAttribute("data-group")), ["mcp", "skills", "plugins", "folders", "tools"]);
  const sec = secs[2];
  assert.strictEqual(sec.getAttribute("aria-label"), "Plugins");
  const h2 = sec.children[0].children[0];
  assert.strictEqual(h2.children[0].getAttribute("data-icon"), "plug");
  assert.strictEqual(h2.textContent, "Plugins");
  assert.strictEqual(sec.children[0].children[1].textContent, "3");
  const rows = sec.querySelectorAll("tbody.crow");
  assert.strictEqual(rows.length, 3);
  const tr = rows[0].children[0];
  assert.strictEqual(tr.children[0].children[0].textContent, "deploy-tools");
  const sub = tr.children[0].children[1];
  assert.strictEqual(sub.querySelector("span.chip").textContent, "has hooks");
  assert.match(sub.textContent, /^Claude Code plugin · Checks a release/);
  assert.deepStrictEqual(tr.children[4].querySelectorAll("button").map((b) => b.textContent), ["View", "Remove…"]);
  assert.strictEqual(tr.children[3].textContent, "infra-prod");
  // An empty Plugins table still shows, like the other two.
  const empty = page({ api: async () => ({ entries: [] }) });
  return empty.lex("loadLibrary")().then(() => {
    assert.deepStrictEqual(empty.body.children.filter((n) => n.tag === "section").map((s) => s.getAttribute("data-group")), ["mcp", "skills", "plugins", "folders", "tools"]);
  });
});

test("View on a plugin row shows its plugin.json from the stored copy; Remove asks the usual dialog and deletes the plugin", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  const sec = p.body.children.filter((n) => n.tag === "section")[2];
  const [view, remove] = sec.querySelectorAll("tbody.crow")[0].children[0].children[4].querySelectorAll("button");
  view.onclick();
  const back = await asks(p, 1);
  assert.ok(p.box.calls.some((c) => c[1] === "/api/library/entries/plugin/deploy-tools/file?path=.claude-plugin%2Fplugin.json"), JSON.stringify(p.box.calls));
  assert.strictEqual(back.opts.title, "deploy-tools");
  answer(back, "confirm");
  remove.onclick();
  const ask = await asks(p, 2);
  assert.strictEqual(ask.opts.title, "Remove deploy-tools from the library?");
  answer(ask, "confirm");
  for (let i = 0; i < 10; i++) await tick();
  assert.deepStrictEqual(L.calls.filter((c) => c[1] === "DELETE").map((c) => c[0]), ["/api/library/entries/plugin/deploy-tools"]);
});

test("the Library page lead line names plugins (P35)", () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  assert.strictEqual(settingsHeadSpec("library", {}).desc, "MCP servers, skills, plugins and programs an agent can use in a box. Each project turns on the ones it needs.");
});

// ---------------------------------------------------------------------------------------------------------------------------
// Step 1: the new help line (P5), and a marketplace or plugin answer no longer reads as a bad answer.

test("step 1's help line is P5, and is gone with the dialog", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  const ask = await asks(p, 1);
  const parent = ask.input.parent;
  const help = parent.children[parent.children.indexOf(ask.input) + 1];
  assert.strictEqual(help.textContent, "A git repository that holds skills or Claude Code plugins, the address of an MCP server, or a download of a program for Linux. Or the full path of a folder on this machine that holds your own programs.");
  answer(ask, "cancel");
  await flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// "Which plugin?" (L2b-A, L2b-long-A)

test("libp2WhichRows: one row per reason, the server's words kept, P11 for a taken name, P10 only with skill folders", () => {
  const p = page();
  const rows = p.run("libp2WhichRows(" + JSON.stringify(MARKET) + ")");
  assert.deepStrictEqual(rows.map((r) => [r.name, r.enabled, r.reason, r.sub]), [
    ["incident-timeline", true, "", "Builds a timeline of an incident from your logs and chat"],
    ["style-guide", true, "", "Checks writing against your team's style guide"],
    ["deploy-tools", false, "taken", "The library already has an entry named deploy-tools."],
    ["cost-lens", false, "unavailable", "It lives in another repository. To add it, use this address: https://github.com/acme/cost-lens"],
    ["far-away", false, "unavailable", "It lives in another repository."],
    ["terraform-pack", false, "unavailable", "Its marketplace adds parts to it that CuliBox does not copy yet."],
    ["Bad Name", false, "unavailable", "Its name is not one CuliBox can use."],
    ["odd-source", false, "unavailable", "CuliBox cannot read where this plugin is kept."],
    ["Skills in this repository (3)", true, "", ""],
  ]);
  assert.deepStrictEqual(rows.map((r) => r.address || ""), ["", "", "", "https://github.com/acme/cost-lens", "", "", "", "", ""]);
  assert.deepStrictEqual(rows.map((r) => !!r.skills), [false, false, false, false, false, false, false, false, true]);
  const none = p.run("libp2WhichRows(" + JSON.stringify(Object.assign({}, MARKET, { skills: 0 })) + ")");
  assert.strictEqual(none.length, MARKET.plugins.length, "no P10 row when the repository holds no skill folder");
  assert.strictEqual(p.run("libp2WhichRows({kind: 'marketplace', plugins: [], skills: 1})").length, 1);
  // A row with a reason is never pickable, even when the name is also taken (the reason says how to add it).
  const both = p.run("libp2WhichRows({plugins:[{name:'x', ok:false, reason:'R.', taken:true}], skills: 0})")[0];
  assert.deepStrictEqual([both.enabled, both.reason, both.sub], [false, "unavailable", "R."]);
});

test("libp2WhichRows: an entry with no usable name is an unpickable row (P12 as its title; a reason that repeats it is not drawn twice), never dropped", () => {
  const p = page();
  const P12 = "Its name is not one CuliBox can use.";
  const rows = p.run("libp2WhichRows(" + JSON.stringify({ plugins: [
    { name: "", ok: false, reason: P12 }, { name: "good", ok: true, description: "d" }, { ok: false, reason: P12 },
  ], skills: 0 }) + ")");
  assert.deepStrictEqual(rows.map((r) => [r.name, r.enabled, r.reason, r.sub]), [
    [P12, false, "unavailable", ""], ["good", true, "", "d"], [P12, false, "unavailable", ""],
  ]);
  // A reason of other words is still the sub-line.
  assert.strictEqual(p.run("libp2WhichRows({plugins:[{name:'', ok:false, reason:'Other words.'}], skills: 0})")[0].sub, "Other words.");
  // Only such entries: the list still opens (there is something to read), it is not the "lists no plugin" answer.
  assert.strictEqual(p.run("libp2WhichRows({plugins:[{name:'', ok:false, reason:'R.'}], skills: 0})").length, 1);
});

test("a marketplace of only unreadable names opens the list with its reasons, and nothing can be ticked", async () => {
  const bad = { kind: "marketplace", where: "acme/ops-plugins", skills: 0, plugins: [{ name: "", ok: false, reason: "Its name is not one CuliBox can use." }] };
  const L = libApi({ "POST /api/library/check": bad });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(p, 2);
  assert.strictEqual(which.opts.title, "Which plugin?");
  answer(which, "cancel");
  await flow;
});

test("a marketplace answer opens Which plugin?: P6 title, the where line, a one-tick radio list, Next, Cancel focused", async () => {
  const L = libApi({ "POST /api/library/check": MARKET });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const ask = await asks(p, 2);
  const o = ask.opts;
  assert.strictEqual(o.title, "Which plugin?");
  assert.strictEqual(o.confirmLabel, "Next");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.focusCancel, true);
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.notes, undefined, "no note here");
  assert.strictEqual(o.extra[0].className, "lib-where");
  assert.strictEqual(o.extra[0].textContent, "github.com/acme/ops-plugins · 4e1f9c2");
  const root = rootOf(p, ask);
  const labels = root.querySelectorAll("label.pfv-check");
  assert.strictEqual(labels.length, 9);
  const radio = (l) => l.querySelector("input");
  assert.deepStrictEqual(labels.map((l) => [radio(l).type, radio(l).checked, radio(l).disabled]), [
    ["radio", true, false], ["radio", false, false], ["radio", false, true], ["radio", false, true], ["radio", false, true], ["radio", false, true], ["radio", false, true], ["radio", false, true], ["radio", false, false],
  ]);
  assert.strictEqual(new Set(labels.map((l) => radio(l).name)).size, 1, "one group: a one-tick list");
  assert.deepStrictEqual(labels.map((l) => l.querySelector("span.pfv-check-t").textContent).slice(0, 4), ["incident-timeline", "style-guide", "deploy-tools", "cost-lens"]);
  assert.strictEqual(labels[0].querySelector("span.pfv-check-d").textContent, "Builds a timeline of an incident from your logs and chat");
  assert.strictEqual(labels[2].querySelector("span.pfv-check-d").textContent, "The library already has an entry named deploy-tools.");
  assert.strictEqual(labels[8].querySelector("span.pfv-check-d"), null, "the P10 row has no description");
  assert.ok(classes(labels[2]).includes("lib2-unpickable"), "an unpickable row is dimmed");
  assert.ok(!classes(labels[0]).includes("lib2-unpickable"));
  assert.strictEqual(ask.ok.disabled, false, "the first pickable plugin is ticked, so Next is on");
  answer(ask, "cancel");
  await flow;
});

test("P8 shows its address in the mono face and a Check this address button (P43) only on a row that has one", async () => {
  const L = libApi({ "POST /api/library/check": MARKET });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const ask = await asks(p, 2);
  const root = rootOf(p, ask);
  const blocks = root.querySelectorAll("div.lib-skill");
  const cost = blocks[3];
  assert.strictEqual(cost.querySelector("span.pfv-check-d").textContent, "It lives in another repository. To add it, use this address: https://github.com/acme/cost-lens");
  assert.strictEqual(cost.querySelector("span.pfv-check-d span.mono").textContent, "https://github.com/acme/cost-lens");
  const btns = root.querySelectorAll("button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Check this address"], "only the cost-lens row has it");
  assert.strictEqual(btns[0].type, "button");
  assert.ok(cost.querySelectorAll("button").length === 1);
  // far-away has P8 without an address: the words alone.
  assert.strictEqual(blocks[4].querySelector("span.pfv-check-d").textContent, "It lives in another repository.");
  assert.strictEqual(blocks[4].querySelector("span.mono"), null);
  answer(ask, "cancel");
  await flow;
});

test("Next re-runs the check with {address, plugin}, shows Checking..., and a plugin answer opens step 2", async () => {
  const L = libApi({ "POST /api/library/check": (b) => (b.plugin ? PLAIN : MARKET) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(p, 2);
  const root = rootOf(p, which);
  const radios = root.querySelectorAll("input");
  radios[1].checked = true; radios[1].onchange(); // style-guide
  answer(which, "confirm");
  const step2 = await asks(p, 3);
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/check").map((c) => c[2]), [{ address: "https://github.com/acme/ops-plugins" }, { address: "https://github.com/acme/ops-plugins", plugin: "style-guide" }]);
  assert.deepStrictEqual(p.box.pendings.map((x) => x.label), ["Checking…", "Checking…"]);
  assert.strictEqual(step2.opts.title, "Add style-guide to the library?");
  answer(step2, "cancel");
  await flow;
});

test("Next on the P10 row re-runs the check with {address, skills: true}, and the 1a skill step follows unchanged", async () => {
  const L = libApi({ "POST /api/library/check": (b) => (b.skills ? SKILL_CHECK : MARKET) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(p, 2);
  const radios = rootOf(p, which).querySelectorAll("input");
  radios[8].checked = true; radios[8].onchange();
  answer(which, "confirm");
  const step2 = await asks(p, 3);
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/check").map((c) => c[2])[1], { address: "https://github.com/acme/ops-plugins", skills: true });
  assert.strictEqual(step2.opts.title, "Add incident-notes to the library?");
  assert.deepStrictEqual(kvsRows(step2.opts.extra[1]).map((r) => r.label), ["Kind", "Updates", "Instructions", "Scripts"]);
  assert.strictEqual(kvsRows(step2.opts.extra[1])[0].value, "Skill");
  answer(step2, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.find((c) => c[0] === "/api/library/add")[2], { check: "c1", skills: ["incident-notes"] });
});

test("Check this address re-runs step 1's check with that address ({address}) as if typed, and its answer is handled like any other", async () => {
  const L = libApi({ "POST /api/library/check": (b) => (b.address === "https://github.com/acme/cost-lens" ? PLAIN : MARKET) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(p, 2);
  rootOf(p, which).querySelectorAll("button")[0].onclick();
  const step2 = await asks(p, 3);
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/check").map((c) => c[2]), [{ address: "https://github.com/acme/ops-plugins" }, { address: "https://github.com/acme/cost-lens" }]);
  assert.strictEqual(step2.opts.title, "Add style-guide to the library?");
  answer(step2, "cancel");
  await flow;
});

test("a refusal after Check this address goes back to step 1 with that address in the field and the server's words under it", async () => {
  const words = "There is no plugin or skill in this repository.";
  const L = libApi({ "POST /api/library/check": (b) => { if (b.address === "https://github.com/acme/cost-lens") throw refusal(words, "not_found", 404); return MARKET; } });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(p, 2);
  rootOf(p, which).querySelectorAll("button")[0].onclick();
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  assert.strictEqual(again.opts.value, "https://github.com/acme/cost-lens");
  const kids = again.input.parent.children;
  const help = kids[kids.indexOf(again.input) + 1];
  assert.strictEqual(help.className, "lib-help err");
  assert.strictEqual(help.textContent, words);
  answer(again, "cancel");
  await flow;
});

test("a refusal of the picked plugin (plugin_elsewhere, no_plugin, unsafe_content) keeps step 1 open with the server's words and the typed address", async () => {
  for (const [code, words] of [["plugin_elsewhere", "It lives in another repository. To add it, use this address: https://github.com/acme/cost-lens"], ["no_plugin", "There is no plugin named gone in this repository."], ["unsafe_content", "CuliBox did not add this: its hooks file could not be read."]]) {
    const L = libApi({ "POST /api/library/check": (b) => { if (b.plugin) throw refusal(words, code, 400); return MARKET; } });
    const p = page({ api: L.api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
    answer(await asks(p, 2), "confirm");
    const again = await asks(p, 3);
    assert.strictEqual(again.opts.title, "Add from somewhere else", code);
    assert.strictEqual(again.opts.value, "https://github.com/acme/ops-plugins", code);
    const kids = again.input.parent.children;
    assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, words, code);
    answer(again, "cancel");
    await flow;
  }
});

test("a marketplace with nothing listed and no skills says it lists no plugin CuliBox can add, not Try again; one with only unavailable rows still opens the list (the reasons and addresses are the help)", async () => {
  const empty = Object.assign({}, MARKET, { skills: 0, plugins: [] });
  const L = libApi({ "POST /api/library/check": empty });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins");
  const again = await asks(p, 2);
  assert.strictEqual(again.opts.title, "Add from somewhere else", "nothing to show: step 1 again with the words");
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, "This marketplace lists no plugin CuliBox can add.");
  answer(again, "cancel");
  await flow;
  // Only unavailable rows: the list opens, nothing is ticked, Next is off.
  const stuck = Object.assign({}, MARKET, { skills: 0, plugins: MARKET.plugins.slice(2) });
  const q = page({ api: libApi({ "POST /api/library/check": stuck }).api });
  const flow2 = q.lex("libpAddStart")();
  answer(await asks(q, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(q, 2);
  assert.strictEqual(which.opts.title, "Which plugin?");
  assert.strictEqual(which.ok.disabled, true);
  answer(which, "cancel");
  await flow2;
});

test("Next is off until a row is ticked: with only P10 pickable nothing is pre-ticked, and ticking it turns Next on", async () => {
  const only = Object.assign({}, MARKET, { plugins: MARKET.plugins.slice(2) });
  const q = page({ api: libApi({ "POST /api/library/check": only }).api });
  const flow = q.lex("libpAddStart")();
  answer(await asks(q, 1), "confirm", "https://github.com/acme/ops-plugins");
  const which = await asks(q, 2);
  assert.strictEqual(which.ok.disabled, true);
  const radios = rootOf(q, which).querySelectorAll("input");
  assert.ok(radios.every((r) => !r.checked));
  radios[radios.length - 1].checked = true; radios[radios.length - 1].onchange();
  assert.strictEqual(which.ok.disabled, false);
  answer(which, "cancel");
  await flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// Step 2 (L2c, L2d)

async function openStep2(check, over) {
  const L = libApi(Object.assign({ "POST /api/library/check": check }, over || {}));
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/acme/ops-plugins/tree/main/plugins/x");
  const ask = await asks(p, 2);
  return { L, p, flow, ask };
}

test("step 2 of a full plugin is L2c: title, where, P3 on top, the rows in P20 order with amber and View, P4 note, Add to library", async () => {
  const { p, flow, ask, L } = await openStep2(FULL);
  const o = ask.opts;
  assert.strictEqual(o.title, "Add incident-timeline to the library?");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.focusCancel, true);
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.confirmLabel, "Add to library");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.input, undefined);
  assert.deepStrictEqual(plain(o.notes), [["CuliBox keeps this exact version until you choose an update. It starts turned off in every project."]]);
  const [where, runs, kvs] = o.extra;
  assert.strictEqual(where.className, "lib-where");
  assert.strictEqual(where.textContent, FULL.where);
  assert.strictEqual(runs.tag, "p");
  assert.strictEqual(runs.className, "lib2-runs");
  assert.strictEqual(runs.textContent, "This plugin runs its own programs in the box. They can use every credential this project holds.");
  assert.strictEqual(kvs.className, "ac-kvs lib-kvs");
  const rows = kvsRows(kvs);
  assert.deepStrictEqual(rows.map((r) => [r.label, r.warn, !!r.view]), [
    ["Kind", false, false], ["Updates", false, false], ["Skills", false, true], ["Commands", false, true], ["Agents", false, true], ["Hooks", false, true], ["MCP servers", false, false],
    ["Programs it starts", false, false], ["Scripts", true, true], ["Extra settings", true, true], ["Settings it asks for", false, false],
  ]);
  const by = Object.fromEntries(rows.map((r) => [r.label, r]));
  assert.strictEqual(by.Kind.value, "Claude Code plugin");
  assert.strictEqual(by.Updates.value, "Newer versions, each after a 14-day wait");
  assert.strictEqual(by.Skills.value, "2 skills: incident-summary, timeline-builder");
  assert.strictEqual(by.Commands.value, "1 command: incident");
  assert.strictEqual(by.Agents.value, "1 agent: log-reader");
  assert.strictEqual(by.Scripts.value, "2 scripts the agent can run: scripts/guard.sh, scripts/notify.sh");
  assert.strictEqual(by["Extra settings"].value, "allowed_tools, model, privacyPolicyUrl, themes/, tools");
  assert.strictEqual(by["Settings it asks for"].value, "CuliBox does not fill these: api_base, incident_token");
  answer(ask, "cancel");
  await flow;
  assert.strictEqual(L.calls.filter((c) => c[0] === "/api/library/add").length, 0, "Cancel adds nothing");
});

test("the Hooks row: one amber line per hook (P21), P41 for a header hook, a hook without a command shows its type, P22 once under them", async () => {
  const { p, flow, ask } = await openStep2(FULL);
  const rows = kvsRows(ask.opts.extra[2]);
  const hooks = rows.find((r) => r.label === "Hooks").cell;
  const lines = hooks.querySelectorAll("div.lib2-lines div");
  assert.deepStrictEqual(lines.map((d) => d.textContent.replace(/View$/, "").trim()), [
    "PreToolUse: scripts/guard.sh",
    "PostToolUse: scripts/notify.sh",
    "SessionStart: prompt",
    "skills/incident-summary/SKILL.md: hooks or allowed tools in its header",
    "Some of its hooks can approve the agent's actions without asking you.",
  ]);
  assert.deepStrictEqual(lines.map((d) => classes(d).includes("lib-warn")), [true, true, true, true, true]);
  assert.strictEqual(lines[0].querySelector("span.mono").textContent, "scripts/guard.sh");
  assert.strictEqual(lines[3].querySelector("span.mono").textContent, "skills/incident-summary/SKILL.md");
  assert.strictEqual(lines[2].querySelector("span.mono"), null);
  assert.strictEqual(hooks.querySelectorAll("button.link").length, 1, "one View for the row");
  assert.strictEqual(lines[4].querySelector("button.link").textContent, "View", "View sits with P22, as drawn");
  answer(ask, "cancel");
  await flow;
});

test("P22 shows exactly when the plugin approves: without approves the hooks are listed and the sentence is not", async () => {
  const noApprove = JSON.parse(JSON.stringify(FULL));
  noApprove.plugin.approves = false;
  noApprove.plugin.hooks = noApprove.plugin.hooks.slice(1, 3);
  const { p, flow, ask } = await openStep2(noApprove);
  const hooks = kvsRows(ask.opts.extra[2]).find((r) => r.label === "Hooks");
  assert.doesNotMatch(hooks.cell.textContent, /approve/);
  assert.deepStrictEqual(hooks.cell.querySelectorAll("div.lib2-lines div").map((d) => d.textContent.replace(/View$/, "").trim()), ["PostToolUse: scripts/notify.sh", "SessionStart: prompt"]);
  assert.ok(hooks.view, "View is still there");
  answer(ask, "cancel");
  await flow;
});

// P22 and P44: the engine's `approves` has two sources (a hook that can approve, or the plugin's permissions setting). Whenever it is true,
// at least one of the two sentences shows; each shows only for its own source.
function approvalRows(over) {
  const p = JSON.parse(JSON.stringify(PLAIN.plugin));
  Object.assign(p, over);
  const pg = page();
  const rows = pg.run("libp2StepRows(" + JSON.stringify(p) + ")");
  const by = Object.fromEntries(rows.map((r) => [r.key, r]));
  const text = (r) => (r ? (r.lines ? r.lines.map((l) => l.lead + l.mono + l.tail) : [r.text]) : null);
  return { hooks: text(by.hooks), extra: text(by.extra), by };
}
const P22 = "Some of its hooks can approve the agent's actions without asking you.";
const P44 = "Its settings can approve the agent's actions without asking you.";
const approvingHook = { event: "PreToolUse", type: "command", command: "x.sh", path: "hooks/hooks.json", approves: true };
const quietHook = { event: "SessionStart", type: "command", command: "y.sh", path: "hooks/hooks.json", approves: false };

test("P22 only from a hook that approves: hooks-only shows P22, no P44, and Extra settings is just its keys", () => {
  const r = approvalRows({ approves: true, hooks: [approvingHook, quietHook], extra: ["themes/"] });
  assert.deepStrictEqual(r.hooks, ["PreToolUse: x.sh", "SessionStart: y.sh", P22]);
  assert.deepStrictEqual(r.extra, ["themes/"]);
});

test("settings-only approval shows P44 under Extra settings (amber, after the keys), and the Hooks row says none, with no P22", () => {
  const r = approvalRows({ approves: true, hooks: [quietHook], extra: ["settings.permissions", "themes/"] });
  assert.deepStrictEqual(r.hooks, ["SessionStart: y.sh"], "a hook that does not approve: no P22");
  assert.deepStrictEqual(r.extra, ["settings.permissions, themes/", P44]);
  assert.ok(r.by.extra.lines.every((l) => l.warn));
  const none = approvalRows({ approves: true, hooks: [], extra: ["settings.permissions"] });
  assert.deepStrictEqual(none.hooks, ["none"]);
  assert.deepStrictEqual(none.extra, ["settings.permissions", P44]);
  // The key is read in any letter case, as Approves reads it.
  assert.deepStrictEqual(approvalRows({ approves: true, hooks: [], extra: ["settings.Permissions"] }).extra.slice(-1), [P44]);
});

test("both sources show both sentences: P22 under the hooks, P44 under Extra settings", () => {
  const r = approvalRows({ approves: true, hooks: [approvingHook], extra: ["settings.permissions"] });
  assert.deepStrictEqual(r.hooks, ["PreToolUse: x.sh", P22]);
  assert.deepStrictEqual(r.extra, ["settings.permissions", P44]);
});

test("approves with no source the page can name shows P44 alone (a row of its own), never nothing; approves false shows neither", () => {
  const r = approvalRows({ approves: true, hooks: [quietHook], extra: [] });
  assert.deepStrictEqual(r.hooks, ["SessionStart: y.sh"]);
  assert.deepStrictEqual(r.extra, [P44]);
  assert.deepStrictEqual(approvalRows({ approves: true, hooks: [], extra: [] }).hooks, ["none"]);
  const off = approvalRows({ approves: false, hooks: [quietHook], extra: ["themes/"] });
  assert.deepStrictEqual(off.hooks, ["SessionStart: y.sh"]);
  assert.deepStrictEqual(off.extra, ["themes/"]);
  assert.strictEqual(approvalRows({ approves: false, hooks: [], extra: [] }).extra, null, "no Extra settings row at all");
});

test("P44 in the dialog: its own amber line under the keys, and the Extra settings View sits with the keys, not after the sentence", async () => {
  const perm = JSON.parse(JSON.stringify(PLAIN));
  perm.plugin.approves = true;
  perm.plugin.manifest = true;
  perm.plugin.extra = ["settings.permissions"];
  const { p, flow, ask } = await openStep2(perm);
  const row = kvsRows(ask.opts.extra[ask.opts.extra.length - 1]).find((r) => r.label === "Extra settings");
  const lines = row.cell.querySelectorAll("div.lib2-lines div");
  assert.deepStrictEqual(lines.map((d) => d.textContent.replace(/View$/, "").trim()), ["settings.permissions", P44]);
  assert.ok(lines[0].querySelector("button.link"), "View is on the keys line");
  assert.strictEqual(lines[1].querySelector("button.link"), null);
  assert.ok(lines.every((d) => classes(d).includes("lib-warn")));
  const hooks = kvsRows(ask.opts.extra[ask.opts.extra.length - 1]).find((r) => r.label === "Hooks");
  assert.strictEqual(hooks.value, "none");
  answer(ask, "cancel");
  await flow;
});

test("the MCP servers row: a plain server with its host, a stdio server with its command (amber), P23 for a server that cannot load", async () => {
  const { p, flow, ask } = await openStep2(FULL);
  const mcp = kvsRows(ask.opts.extra[2]).find((r) => r.label === "MCP servers").cell;
  const lines = mcp.querySelectorAll("div.lib2-lines div");
  assert.deepStrictEqual(lines.map((d) => d.textContent), ["incident-db db.acme.example", "status-feed — uses http; a box connects over https only", "local-tool node server.js"]);
  assert.deepStrictEqual(lines.map((d) => classes(d).includes("lib-warn")), [false, true, true]);
  assert.strictEqual(lines[0].querySelector("span.mono").textContent, "db.acme.example");
  assert.strictEqual(lines[2].querySelector("span.mono").textContent, "node server.js");
  answer(ask, "cancel");
  await flow;
});

test("Programs it starts: the P42 forms, one amber mono line each, and lsp servers count as programs", async () => {
  const { p, flow, ask } = await openStep2(FULL);
  const prog = kvsRows(ask.opts.extra[2]).find((r) => r.label === "Programs it starts").cell;
  const lines = prog.querySelectorAll("div.lib2-lines div");
  assert.deepStrictEqual(lines.map((d) => d.textContent), [
    "monitor: tail -f .incident/live.log",
    "bin/incident-cli",
    "workflow: workflows/postmortem.js",
    "module: hooksModule",
    "binaries: tool",
    "lsp: typescript-language-server --stdio",
  ]);
  assert.ok(lines.every((d) => classes(d).includes("lib-warn")));
  assert.strictEqual(prog.querySelector("button.link"), null, "no View on this row, as drawn");
  answer(ask, "cancel");
  await flow;
});

test("step 2 of a plugin with nothing that runs is L2d: no P3, Hooks, Programs it starts and Scripts say none, empty rows are left out", async () => {
  const { p, flow, ask } = await openStep2(PLAIN);
  const o = ask.opts;
  assert.strictEqual(o.extra.length, 2, "where and the rows, no sentence");
  assert.strictEqual(o.extra[0].textContent, PLAIN.where);
  const rows = kvsRows(o.extra[1]);
  assert.deepStrictEqual(rows.map((r) => [r.label, r.value, r.warn, !!r.view]), [
    ["Kind", "Claude Code plugin", false, false],
    ["Updates", "Newer versions, each after a 14-day wait", false, false],
    ["Skills", "1 skill: style-check", false, true],
    ["Commands", "1 command: style", false, true],
    ["Hooks", "none", false, false],
    ["Programs it starts", "none", false, false],
    ["Scripts", "none", false, false],
  ]);
  answer(ask, "cancel");
  await flow;
});

test("P3 shows exactly when runs is true (not from the other fields)", async () => {
  const p0 = page();
  assert.strictEqual(p0.run("libp2Sentence(" + JSON.stringify(FULL.plugin) + ")"), "This plugin runs its own programs in the box. They can use every credential this project holds.");
  assert.strictEqual(p0.run("libp2Sentence(" + JSON.stringify(PLAIN.plugin) + ")"), "");
  const runsOnly = Object.assign({}, PLAIN.plugin, { runs: true });
  assert.notStrictEqual(p0.run("libp2Sentence(" + JSON.stringify(runsOnly) + ")"), "");
  const hooksNoRuns = Object.assign({}, FULL.plugin, { runs: false });
  assert.strictEqual(p0.run("libp2Sentence(" + JSON.stringify(hooksNoRuns) + ")"), "", "the engine decides runs; the page does not second-guess it");
});

test("libp2StepRows: the keys in P20 order with View targets as paths inside the plugin (the R13 prefix is added by the dialog)", () => {
  const p = page();
  const rows = p.run("libp2StepRows(" + JSON.stringify(FULL.plugin) + ")");
  assert.deepStrictEqual(rows.map((r) => r.key), ["skills", "commands", "agents", "hooks", "mcp", "programs", "scripts", "extra", "asks"]);
  const view = Object.fromEntries(rows.map((r) => [r.key, r.view || null]));
  assert.deepStrictEqual(view.skills, ["skills/incident-summary/SKILL.md", "skills/timeline-builder/SKILL.md"]);
  assert.deepStrictEqual(view.commands, ["commands/incident.md"]);
  assert.deepStrictEqual(view.agents, ["agents/log-reader.md"]);
  assert.deepStrictEqual(view.hooks, ["hooks/hooks.json", ".claude-plugin/plugin.json", "skills/incident-summary/SKILL.md"], "each hook file once, in order");
  assert.deepStrictEqual(view.scripts, ["scripts/guard.sh", "scripts/notify.sh"]);
  assert.deepStrictEqual(view.extra, ["skills/incident-summary/SKILL.md", "commands/incident.md", "agents/log-reader.md", ".claude-plugin/plugin.json"], "the files whose header carries a key, then the manifest for a manifest key");
  // No plugin.json (the file is optional): it is never offered, whatever the other keys are.
  const noManifest = p.run("libp2StepRows(" + JSON.stringify(Object.assign({}, FULL.plugin, { manifest: false })) + ")").find((r) => r.key === "extra");
  assert.deepStrictEqual(noManifest.view, ["skills/incident-summary/SKILL.md", "commands/incident.md", "agents/log-reader.md"]);
  assert.strictEqual(view.mcp, null);
  assert.strictEqual(view.programs, null);
  assert.strictEqual(view.asks, null);
  assert.deepStrictEqual(p.run("libp2StepRows(" + JSON.stringify(PLAIN.plugin) + ")").map((r) => r.key), ["skills", "commands", "hooks", "programs", "scripts"]);
});

test("a View in step 2 closes the dialog, shows the file at <name>/<path> from the check, and asks step 2 again with Back", async () => {
  const { p, flow, ask } = await openStep2(FULL);
  const rows = kvsRows(ask.opts.extra[2]);
  const scripts = rows.find((r) => r.label === "Scripts");
  scripts.view.onclick();
  const back = await asks(p, 3);
  const urls = p.box.calls.filter((c) => c[0] === "fetch").map((c) => c[1]);
  assert.deepStrictEqual(urls, [
    "/api/library/check/c9/file?path=" + encodeURIComponent("incident-timeline/scripts/guard.sh"),
    "/api/library/check/c9/file?path=" + encodeURIComponent("incident-timeline/scripts/notify.sh"),
  ]);
  assert.strictEqual(back.opts.title, "incident-timeline");
  assert.deepStrictEqual(plain(back.opts.extra.filter((n) => classes(n).includes("lib-file-path")).map((n) => n.textContent)), ["scripts/guard.sh", "scripts/notify.sh"]);
  answer(back, "confirm");
  const again = await asks(p, 4);
  assert.strictEqual(again.opts.title, "Add incident-timeline to the library?", "step 2 again");
  answer(again, "cancel");
  await flow;
});

test("a Skills View shows each skill's file and a Hooks View each hook file", async () => {
  const { p, flow, ask } = await openStep2(FULL);
  const rows = kvsRows(ask.opts.extra[2]);
  rows.find((r) => r.label === "Skills").view.onclick();
  const back = await asks(p, 3);
  assert.deepStrictEqual(plain(back.opts.extra.filter((n) => classes(n).includes("lib-file-path")).map((n) => n.textContent)), ["skills/incident-summary/SKILL.md", "skills/timeline-builder/SKILL.md"]);
  answer(back, "confirm");
  const again = await asks(p, 4);
  kvsRows(again.opts.extra[2]).find((r) => r.label === "Hooks").cell.querySelector("button.link").onclick();
  const back2 = await asks(p, 5);
  assert.deepStrictEqual(plain(back2.opts.extra.filter((n) => classes(n).includes("lib-file-path")).map((n) => n.textContent)), ["hooks/hooks.json", ".claude-plugin/plugin.json", "skills/incident-summary/SKILL.md"]);
  answer(back2, "confirm");
  answer(await asks(p, 6), "cancel");
  await flow;
});

test("Add to library posts {check, plugin: name}, then reloads the list; the entry is added as the page shows it", async () => {
  const { p, flow, ask, L } = await openStep2(PLAIN);
  answer(ask, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.map((c) => c.slice(0, 2)), [["/api/library/check", "POST"], ["/api/library/add", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(L.calls[1][2], { check: "c8", plugin: "style-guide" });
});

test("a refusal of the add (name_taken, too_many, expired) goes back to step 1 with the server's words", async () => {
  const words = "The library already has an entry named style-guide.";
  const { p, flow, ask } = await openStep2(PLAIN, { "POST /api/library/add": refusal(words, "name_taken", 409) });
  answer(ask, "confirm");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, words);
  answer(again, "cancel");
  await flow;
});

test("a plugin answer with no plugin object reads as a bad answer (step 1 with the words), never a blank step 2", async () => {
  const { p, flow, ask } = await openStep2({ check: "c", kind: "plugin", where: "w" });
  assert.strictEqual(ask.opts.title, "Add from somewhere else");
  const kids = ask.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(ask.input) + 1].textContent, "CuliBox could not read the answer to this check. Try again.");
  answer(ask, "cancel");
  await flow;
});

test("the 1a skill and MCP answers still reach their own steps", async () => {
  const sk = await openStep2(SKILL_CHECK);
  assert.strictEqual(sk.ask.opts.title, "Add incident-notes to the library?");
  assert.strictEqual(kvsRows(sk.ask.opts.extra[1])[0].value, "Skill");
  answer(sk.ask, "cancel");
  await sk.flow;
  const mcp = await openStep2({ check: "c2", kind: "mcp", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com", name: "example-kb" });
  assert.strictEqual(mcp.ask.opts.title, "Add example-kb to the library?");
  assert.strictEqual(mcp.ask.opts.input, true);
  answer(mcp.ask, "cancel");
  await mcp.flow;
});

// ---------------------------------------------------------------------------------------------------------------------------
// libraryupdates.js: the header key fold (Task 8b made Go read a header key the same way).

test("the update screen reads allowed-tools like the engine: letter case, - and _ do not count", () => {
  const U = require("../static/libraryupdates.js");
  const text = (item) => U.libuWhatsNew({ items: [item] }, "x").items[0].text;
  for (const key of ["allowed-tools", "allowed_tools", "Allowed-Tools", "allowedTools", "ALLOWEDTOOLS"]) {
    assert.strictEqual(text({ kind: "new_setting", key, value: "read, grep", path: "SKILL.md" }), "New setting: runs these tools without asking: read, grep", key);
    assert.strictEqual(text({ kind: "changed_setting", key, value: "read" }), "Changed setting: runs these tools without asking: read", key);
  }
  // Another key stays a plain setting; so does an allowed-tools key with no value (as before) and a longer key that merely contains it.
  assert.strictEqual(text({ kind: "new_setting", key: "model", value: "x" }), "New setting: model");
  assert.strictEqual(text({ kind: "new_setting", key: "allowed_tools", value: "" }), "New setting: allowed_tools");
  assert.strictEqual(text({ kind: "new_setting", key: "allowedtoolsx", value: "x" }), "New setting: allowedtoolsx");
});

// ---------------------------------------------------------------------------------------------------------------------------
// The words: each P-row is one constant with its exact text.

test("every LIBP_ word is its row of the Words table, exactly", () => {
  const P = require("../static/libraryplugins.js");
  const W = [
    ["P2", "LIBP_KIND", null, "Claude Code plugin"],
    ["P3", "LIBP_RUNS", null, "This plugin runs its own programs in the box. They can use every credential this project holds."],
    ["P6", "LIBP_WHICH_TITLE", null, "Which plugin?"],
    ["P7", "LIBP_NEXT", null, "Next"],
    ["P10", "LIBP_SKILLS_ROW", [3], "Skills in this repository (3)"],
    ["P22", "LIBP_APPROVES", null, "Some of its hooks can approve the agent's actions without asking you."],
    ["P24", "LIBP_ASKS", ["a, b"], "CuliBox does not fill these: a, b"],
    ["P25", "LIBP_CHIP_HOOKS", null, "has hooks"],
    ["P41", "LIBP_HEADER_HOOK", null, ": hooks or allowed tools in its header"],
    ["P44", "LIBP_SETTINGS_APPROVE", null, "Its settings can approve the agent's actions without asking you."],
    ["P42", "LIBP_MONITOR", null, "monitor: "],
    ["P42", "LIBP_WORKFLOW", null, "workflow: "],
    ["P42", "LIBP_LSP", null, "lsp: "],
    ["P42", "LIBP_BINARIES", null, "binaries: "],
    ["P42", "LIBP_MODULE", null, "module: "],
    ["P42", "LIBP_SEP", null, ": "],
    ["P23", "LIBP_SERVER_LEFT_OUT", ["feed", "uses http; a box connects over https only"], "feed — uses http; a box connects over https only"],
    ["P21", "LIBP_HOOK", ["SessionStart", "prompt"], "SessionStart: prompt"],
    ["P43", "LIBP_CHECK_ADDRESS", null, "Check this address"],
    ["P12", "LIBP_NAME_UNUSABLE", null, "Its name is not one CuliBox can use."], // draft (final review M2): the title of a row with no usable name
    ["M1", "LIBP_NO_PLUGIN", null, "This marketplace lists no plugin CuliBox can add."], // draft (final review M1)
  ];
  for (const [row, c, args, want] of W) {
    assert.ok(c in P, c + " is exported");
    assert.strictEqual(args === null ? P[c] : P[c](...args), want, row + " " + c);
  }
  const labels = P.LIBP_LABELS;
  assert.deepStrictEqual([labels.skills, labels.commands, labels.agents, labels.hooks, labels.mcp, labels.programs, labels.scripts, labels.extra, labels.asks],
    ["Skills", "Commands", "Agents", "Hooks", "MCP servers", "Programs it starts", "Scripts", "Extra settings", "Settings it asks for"]);
  assert.deepStrictEqual(Object.keys(P).filter((k) => /^LIBP_/.test(k) && !W.some((r) => r[1] === k) && k !== "LIBP_LABELS"), [], "every exported word has a row here");
});
