"use strict";
// Library slice 3b, Task 12: a project's tools on the phone's editor, New session and the left-out lines (mocks T8 and T9 of
// 2026-12-22). The desktop project block's tests are pfv-library.test.js'. The words are typed from the plan's Words table, not read
// from the code; the server shapes are Task 7's (library_preview_api.go, library/compose_tool.go).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage } = require("./phoneeditor.js");
const { pfvReadView } = require("../static/profileview.js");
const { reachRows, reachSummary, reachLeftOut } = require("../static/spawnpreview.js");
const { mcpLineText, mcpLeftOutLines } = require("../static/accessmodel.js");
const { dropsRow, shadowRow, toastDropsSuffix } = require("../static/steerrail.js");
const { libCount, libReachValue, libProblems, libPhoneProblemText } = require("../static/librarymodel.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => (v === undefined ? undefined : JSON.parse(JSON.stringify(v)));
const tick = () => new Promise((r) => setImmediate(r));

const tool = (name, state, over, entry) => Object.assign({
  name, kind: "tool", origin: "shipped", description: "Does " + name + " things", source: { type: "release" }, version: {}, scripts: 0, extra: [], on_in: [],
  tool: Object.assign({ version: "1.0.0", installer: "release", host: "github.com", programs: [name], hosts: [], recent: false, state }, over),
}, entry);
const ENTRIES = [
  { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" } },
  { name: "pre-flight", kind: "skill", origin: "shipped", scripts: 0, source: { type: "image" } },
  { name: "deploy-tools", kind: "plugin", origin: "added", source: { type: "git" }, plugin: {} },
  { name: "ops-scripts", kind: "folder", origin: "added", source: { type: "folder" }, path: "/home/user/ops/bin", programs: 8 },
  tool("kubectl", "ready"),
  tool("terragrunt", "not_installed"),
  tool("gitleaks", "failed", { failed_code: "download", failed_text: "The download failed." }),
  tool("eksctl", "installing"),
  tool("gcloud", "no_arch"),
];
const pick = (kind, name) => ({ kind, name });
const NOT_YET = "Not installed yet.";
const FAILED = "Its install failed.";
const NO_ARCH = "Not available for this computer's processor.";
const VM_LINE = "needs a box VM restart first: press Apply in Settings › VM folders";

// ---------------------------------------------------------------------------------------------------------------------------
// The read view, and the words the four surfaces share.

test("the read view lists Tools after Program folders", () => {
  const doc = { name: "infra-prod", runtime: "box", bin: "claude", library: [pick("tool", "terragrunt"), pick("folder", "ops-scripts"), pick("mcp", "grafana")] };
  const view = { name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude" };
  const rows = pfvReadView({ view, doc, library: { entries: ENTRIES, tokens: [] } }).blocks.find((b) => b.id === "library").rows;
  assert.deepStrictEqual(rows.map((r) => [r.kind, r.line, r.attn]), [["MCP", "grafana", ""], ["Program folders", "ops-scripts", ""], ["Tools", "terragrunt", "1 needs attention"]]);
});

test("a server whose tool left the Library has the server side's code, tool_gone", () => {
  const server = { kind: "mcp", name: "lost-mcp", source: { type: "tool", tool: "gone-tool" } };
  assert.deepStrictEqual(libProblems(server, {}, [], ENTRIES).map((p) => [p.code, p.text]), [["tool_gone", "Its tool gone-tool is no longer in your Library."]]);
});

test("libProblems words a tool by its state, and the phone shows the same words with no action", () => {
  const of = (name) => libProblems(ENTRIES.find((e) => e.name === name), {}, []);
  assert.deepStrictEqual(of("kubectl"), []);
  assert.deepStrictEqual(of("terragrunt").map((p) => [p.code, p.text]), [["tool_missing", NOT_YET]]);
  assert.deepStrictEqual(of("gitleaks").map((p) => [p.code, p.text]), [["tool_failed", FAILED]]);
  assert.deepStrictEqual(of("eksctl").map((p) => [p.code, p.text]), [["tool_installing", "Installing…"]]);
  assert.deepStrictEqual(of("gcloud").map((p) => [p.code, p.text]), [["tool_arch", NO_ARCH]]);
  assert.deepStrictEqual(libProblems(tool("x", "failed", { failed_code: "cancelled" }), {}, []).map((p) => p.text), [NOT_YET]);
  assert.deepStrictEqual(libProblems(tool("x", "unknown", { failed_text: "Its files cannot be read." }), {}, []).map((p) => p.text), ["Its files cannot be read."]);
  assert.deepStrictEqual(libProblems(tool("x", "unknown"), {}, []).map((p) => p.text), ["Not available in this box."]);
  assert.deepStrictEqual(libProblems(tool("x", ""), {}, []), [], "no tool store: nothing is claimed");
  assert.strictEqual(libPhoneProblemText(of("terragrunt")[0]), NOT_YET);
  assert.strictEqual(libPhoneProblemText(of("gitleaks")[0]), FAILED);
});

test("libCount and libReachValue name the tools last", () => {
  assert.strictEqual(libCount(["grafana"], [], [], [], ["a", "b"]), "library: 1 MCP server, 2 tools");
  assert.strictEqual(libCount([], [], [], 1, 1), "library: 1 folder, 1 tool");
  assert.strictEqual(libCount([], [], [], [], []), "");
  assert.strictEqual(libReachValue(["grafana"], ["pre-flight"], ["deploy-tools"], ["ops-scripts"], ["eksctl", "sops"]), "MCP grafana · Skills pre-flight · Plugins deploy-tools · Folders ops-scripts · Tools eksctl, sops");
  assert.strictEqual(libReachValue([], [], [], [], ["eksctl"]), "Tools eksctl");
});

// ---------------------------------------------------------------------------------------------------------------------------
// The left-out lines.

const drop = (code, name, over) => Object.assign({ kind: "tool", name, entry: name, code }, over);
const SHADOW = "the box's own terragrunt is used";
const LINES = [
  [drop("tool_missing", "terragrunt"), "terragrunt — not installed yet"],
  [drop("tool_failed", "gitleaks"), "gitleaks — install failed"],
  [drop("tool_arch", "gcloud"), "gcloud — not available for this computer's processor"],
  // The server sends this one's words: they name the program.
  [drop("tool_shadow", "terragrunt", { reason: SHADOW }), "terragrunt — " + SHADOW],
  [drop("tool_cap", "sops", { reason: "engine words" }), "sops — a box can take at most 32 tool folders"],
  [drop("vm_not_shared", "kubectl"), "kubectl — " + VM_LINE],
  [drop("not_in_library", "lost"), "lost — is not in the library"],
];
const noKind = (d) => Object.assign({}, d, { kind: undefined });

test("mcpLineText words each tool code, and mcpLeftOutLines passes the reason on for tool_shadow", () => {
  for (const [d, want] of LINES) assert.deepStrictEqual(mcpLeftOutLines([noKind(d)], null, "").lines.map((l) => l.text), [want], d.code);
  assert.strictEqual(mcpLineText({ name: "x", code: "tool_shadow" }, false), "x — a program of the same name is used", "no words from the server: it must not read as left out");
});

test("a running session's rail words a tool drop as New session does", () => {
  for (const [d, want] of LINES.filter(([d]) => d.code !== "tool_shadow")) {
    const r = dropsRow({ id: "s1", bundle_drops: [Object.assign({ reason: "engine words" }, d)] });
    assert.strictEqual(r.v, want, d.code);
    assert.strictEqual(r.home, undefined, "no Access link: there is nothing to allow");
  }
  assert.strictEqual(dropsRow({ bundle_drops: [drop("tool_missing", "")] }), null, "a nameless coded drop draws nothing");
});

test("a shadowed program has a row of its own: its tool is in the box, so nothing heads it as left out", () => {
  const own = drop("tool_shadow", "terragrunt", { reason: SHADOW });
  const folder = { kind: "folder", name: "ops-scripts", code: "tool_shadow", reason: SHADOW };
  assert.strictEqual(dropsRow({ bundle_drops: [own, folder] }), null);
  assert.strictEqual(dropsRow({ bundle_drops: [own, folder] }, { skipCoded: true }), null);
  assert.deepStrictEqual(shadowRow({ bundle_drops: [own, folder] }), { k: "tools", v: "terragrunt — " + SHADOW + "; ops-scripts — " + SHADOW, wrap: true });
  const both = { bundle_drops: [own, drop("tool_missing", "sops")] };
  assert.strictEqual(dropsRow(both).v, "sops — not installed yet");
  assert.strictEqual(shadowRow(both).v, "terragrunt — " + SHADOW);
  assert.strictEqual(shadowRow({ bundle_drops: [drop("tool_missing", "sops")] }), null);
  assert.strictEqual(shadowRow({ bundle_drops: [drop("tool_shadow", "", { reason: SHADOW })] }), null, "no name: no line");
  assert.strictEqual(shadowRow({}), null);
  assert.match(read("steerrail.js"), /dropsRow\(s\), shadowRow\(s\),/, "the rail draws it beside the left-out row");
});

test("the spawn toast does not count a shadowed program as something left out", () => {
  assert.strictEqual(toastDropsSuffix([drop("tool_shadow", "terragrunt", { reason: SHADOW })]), "");
  assert.strictEqual(toastDropsSuffix([drop("tool_shadow", "terragrunt"), drop("tool_missing", "sops")]), " · box left out 1: sops");
});

// ---------------------------------------------------------------------------------------------------------------------------
// New session.

const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", network: "allowlist", editable: true };
const LIB = {
  mcp: [{ name: "grafana", entry: "grafana" }], skills: [], folders: [], tools: [{ name: "eksctl", programs: ["eksctl"] }, { name: "sops", programs: ["sops"] }],
  left_out: [drop("tool_missing", "terragrunt"), drop("tool_failed", "gitleaks")],
};
const input = (library, over) => Object.assign({ tier: "box", profile: PROFILE, meta: {}, cwd: "~/infra", mcpRows: reachLeftOut(null, library), library }, over);
const parts = (library) => reachSummary(input(library));
const words = (library) => parts(library).map((p) => p.t).filter((t) => /tool|^library:/.test(t));
const libRow = (library, over) => reachRows(input(library, over)).find((r) => r.id === "library");

test("New session: the Library row lists the tools after Tools, then each left-out tool's line", () => {
  const r = libRow(LIB);
  assert.strictEqual(r.v, "MCP grafana · Tools eksctl, sops");
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.text), ["terragrunt — not installed yet", "gitleaks — install failed"]);
  assert.ok(r.libLines.lines.every((l) => l.allow === false));
  assert.strictEqual(reachRows(input(LIB)).find((x) => x.id === "mcp"), undefined, "a tool is never an MCP server");
  assert.strictEqual(reachLeftOut(null, LIB), null);
});

test("New session: the lines keep the groups' order, folders then tools", () => {
  const r = libRow({ mcp: [], skills: [], left_out: [drop("tool_missing", "t"), { kind: "folder", name: "f", code: "folder_gone" }, { kind: "skill", name: "s", code: "not_in_library" }] });
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.name), ["s", "f", "t"]);
});

test("New session: the summary counts 1 tool or N tools, and N tools left out in amber only when there are some", () => {
  assert.deepStrictEqual(words(LIB), ["library: 1 MCP server, 2 tools", "2 tools left out"]);
  const amber = parts(LIB).find((p) => p.t === "2 tools left out");
  assert.strictEqual(amber.tone, "warn");
  assert.notStrictEqual(amber.closed, true, "it is drawn with the box open too");
  assert.deepStrictEqual(words(Object.assign({}, LIB, { tools: [{ name: "a" }], left_out: [drop("tool_cap", "b")] })), ["library: 1 MCP server, 1 tool", "1 tool left out"]);
  assert.deepStrictEqual(words(Object.assign({}, LIB, { left_out: [] })), ["library: 1 MCP server, 2 tools"]);
});

test("New session: a shadowed program is a line, not a tool or a folder left out", () => {
  const lib = {
    mcp: [], skills: [], folders: [{ name: "ops-scripts", programs: 8 }], tools: [{ name: "terragrunt" }],
    left_out: [drop("tool_shadow", "terragrunt", { reason: SHADOW }), { kind: "folder", name: "ops-scripts", code: "tool_shadow", reason: SHADOW }],
  };
  assert.deepStrictEqual(parts(lib).filter((p) => p.tone === "warn" && /left out/.test(p.t)), []);
  assert.deepStrictEqual(libRow(lib).libLines.lines.map((l) => l.text), ["ops-scripts — " + SHADOW, "terragrunt — " + SHADOW]);
  assert.strictEqual(libRow(lib).v, "Folders ops-scripts · Tools terragrunt");
  assert.strictEqual(reachLeftOut(null, lib), null);
});

test("New session: a preview of left-out tools alone still draws the row; Host and a project with no tool say nothing of them", () => {
  const gone = { mcp: [], skills: [], left_out: [drop("tool_missing", "terragrunt")] };
  assert.strictEqual(libRow(gone).v, "");
  assert.strictEqual(libRow(gone).libLines.lines.length, 1);
  assert.deepStrictEqual(words(gone), ["1 tool left out"]);
  assert.strictEqual(libRow(LIB, { tier: "host" }), undefined);
  assert.deepStrictEqual(reachSummary(input(LIB, { tier: "host" })).map((p) => p.t).filter((t) => /tool/.test(t)), []);
  assert.deepStrictEqual(words({ mcp: [{ name: "grafana" }], skills: [], left_out: [] }), ["library: 1 MCP server"]);
});

test("New session with no require: the tool words come from librarytools.js as the page loads it", () => {
  const ctx = vm.createContext({});
  const order = [...read("index.html").matchAll(/<script src="\/([\w-]+\.js)"/g)].map((m) => m[1]);
  const need = ["fsops.js", "tier.js", "libraryfolders.js", "librarytools.js", "accessmodel.js", "librarymodel.js", "spawnpreview.js"];
  for (const f of order.filter((s) => need.includes(s))) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  ctx.input = input(LIB);
  const got = plain(vm.runInContext("[reachSummary(input).map((p) => p.t), reachRows(input).find((r) => r.id === 'library').v]", ctx));
  assert.ok(got[0].includes("library: 1 MCP server, 2 tools") && got[0].includes("2 tools left out"), JSON.stringify(got[0]));
  assert.ok(got[1].endsWith("Tools eksctl, sops"), got[1]);
});

test("spawnpanel.js keeps the preview's tools: it rebuilds the reply field by field", async () => {
  const src = read("spawnpanel.js");
  const at = src.indexOf("function spawnLibFetch(");
  const ctx = vm.createContext({ api: async () => LIB, deadlineSignal: () => undefined, renderSpawnReach: () => {}, setTimeout: () => 1, clearTimeout: () => {}, PENDING_DELAY_MS: 300, encodeURIComponent, Array });
  vm.runInContext(src.match(/^const spawnLib = .*$/m)[0] + "\n" + src.slice(at, src.indexOf("\n}\n", at) + 2), ctx);
  vm.runInContext('spawnLibFetch({ name: "infra-prod" }, "")', ctx);
  await tick();
  assert.deepStrictEqual(plain(vm.runInContext('spawnLibFetch({ name: "infra-prod" }, "")', ctx)).tools, LIB.tools);
});

// ---------------------------------------------------------------------------------------------------------------------------
// The phone's editor, over phoneeditor.js with no require, as the page runs it.

const PICKS = [pick("folder", "ops-scripts"), pick("mcp", "grafana"), pick("tool", "eksctl"), pick("tool", "gcloud"), pick("tool", "gitleaks"), pick("tool", "kubectl"), pick("tool", "terragrunt")];
const STORED = { work: { name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", library: PICKS } };

// o.entries: what GET /api/library answers, read at each ask; o.pending: the box VM's data_pending (a Mac).
async function phone(o) {
  const opts = o || {};
  const p = editorPage({ stored: opts.stored || STORED, profiles: [{ name: "work", editable: true, runtime: "box" }] });
  p.box.stEntries = [];
  p.box.pfvRegisterEditor = () => {};
  const timers = [];
  p.box.setTimeout = (fn, ms) => { timers.push({ fn, ms }); return timers.length; };
  p.box.clearTimeout = () => {};
  p.timers = timers;
  p.entries = opts.entries || ENTRIES;
  p.lists = 0;
  const before = p.box.api;
  p.box.api = async (u, op) => {
    if (u !== "/api/library") return before(u, op);
    p.lists++;
    return { entries: p.entries };
  };
  new vm.Script(read("pfv-library.js"), { filename: "pfv-library.js" }).runInContext(p.ctx);
  p.open("work");
  await p.flush();
  for (let i = 0; i < 5; i++) await tick();
  return p;
}
const lines = (p) => p.$("pf-lib-list").children.filter((n) => !n.className.split(" ").includes("pf-lib-toks")).map((n) => {
  if (n.tag !== "label") return "# " + n.textContent;
  const t = n.querySelector(".pf-st-text");
  const need = t.querySelector(".lib-need");
  return (n.querySelector("input").checked ? "[x] " : "[ ] ") + t.children[0].textContent + (need ? " -- " + need.textContent : "");
});
const toolRows = (p) => { const r = lines(p); return r.slice(r.indexOf("# Tools")); };
const rowOf = (p, name) => p.$("pf-lib-list").children.find((n) => n.tag === "label" && n.querySelector(".pf-st-text").children[0].textContent === name);
const tickRow = (p, name, on) => {
  const cb = rowOf(p, name).querySelector("input");
  cb.checked = on;
  cb.dispatchEvent({ type: "change" });
};

test("phone: Tools is the last group, a tick per tool, and a ticked one says what is wrong with no action", async () => {
  const p = await phone();
  assert.deepStrictEqual(lines(p), [
    "# MCP servers", "[x] grafana", "# Skills", "[ ] pre-flight", "# Plugins", "[ ] deploy-tools", "# Program folders", "[x] ops-scripts",
    "# Tools", "[x] kubectl", "[x] terragrunt -- " + NOT_YET, "[x] gitleaks -- " + FAILED, "[x] eksctl -- Installing…", "[x] gcloud -- " + NO_ARCH,
  ]);
  assert.strictEqual(p.$("pf-lib-list").querySelectorAll("button").length, 0);
  assert.deepStrictEqual(rowOf(p, "kubectl").querySelector(".pf-st-text").children.map((c) => c.textContent), ["kubectl"], "no chip, no [object Object]");
  const need = (name) => rowOf(p, name).querySelector(".lib-need").className.split(" ");
  assert.ok(need("eksctl").includes("lib-busy") && !need("terragrunt").includes("lib-busy"), "installing is muted");
  tickRow(p, "terragrunt", false);
  assert.strictEqual(toolRows(p)[2], "[ ] terragrunt");
});

test("phone: an unticked tool draws no line, and ticking one that is not installed says so at once", async () => {
  const p = await phone({ stored: { work: Object.assign({}, STORED.work, { library: [pick("mcp", "grafana")] }) } });
  assert.deepStrictEqual(toolRows(p), ["# Tools", "[ ] kubectl", "[ ] terragrunt", "[ ] gitleaks", "[ ] eksctl", "[ ] gcloud"]);
  tickRow(p, "terragrunt", true);
  assert.strictEqual(toolRows(p)[2], "[x] terragrunt -- " + NOT_YET);
  assert.deepStrictEqual(plain(p.run("readForm()").library), [pick("mcp", "grafana"), pick("tool", "terragrunt")]);
});

test("phone: readForm keeps the tool picks, and a save without touching them sends them", async () => {
  const p = await phone();
  assert.deepStrictEqual(plain(p.run("readForm()").library), PICKS);
  assert.strictEqual(p.run("pfFormIsDirty()"), false);
  await p.run("saveProfile()");
  assert.deepStrictEqual(plain(p.sent.filter((s) => s[0] === "PUT")[0][2].library), PICKS);
});

test("phone: the installing line goes when the tool is ready, and the form keeps its ticks", async () => {
  const p = await phone();
  tickRow(p, "kubectl", false);
  assert.deepStrictEqual(p.timers.filter((t) => t.ms === 2000).length, 1);
  const before = rowOf(p, "eksctl");
  p.entries = ENTRIES.map((e) => (e.name === "eksctl" ? tool("eksctl", "ready") : e));
  for (const t of p.timers.splice(0)) t.fn();
  for (let i = 0; i < 5; i++) await tick();
  assert.strictEqual(rowOf(p, "eksctl"), before, "the rows stay: only the words change");
  assert.deepStrictEqual(toolRows(p).filter((r) => /eksctl|kubectl/.test(r)), ["[ ] kubectl", "[x] eksctl"]);
  assert.strictEqual(p.timers.filter((t) => t.ms === 2000).length, 0);
});

test("phone: a project with a tool turned on asks for the list again when its editor opens", async () => {
  const p = await phone();
  const asked = p.lists;
  p.open("work");
  await p.flush();
  assert.strictEqual(p.lists, asked + 1);
  const none = await phone({ stored: { work: Object.assign({}, STORED.work, { library: [pick("mcp", "grafana")] }) } });
  const first = none.lists;
  none.open("work");
  await none.flush();
  assert.strictEqual(none.lists, first, "no tool: the list at hand is enough, as before");
});

const server = (name, from) => ({ name, kind: "mcp", origin: "added", source: { type: "tool", tool: from, command: from }, version: {}, scripts: 0, extra: [], on_in: [] });

test("phone on a Mac: a tool the list says the box VM lacks says so, with no link", async () => {
  const p = await phone({ entries: ENTRIES.map((e) => (e.name === "kubectl" ? tool("kubectl", "ready", { not_shared: true }) : e)) });
  assert.strictEqual(toolRows(p)[1], "[x] kubectl -- kubectl — " + VM_LINE);
  assert.strictEqual(toolRows(p)[2], "[x] terragrunt -- " + NOT_YET);
  assert.strictEqual(p.$("pf-lib-list").querySelectorAll("button").length, 0);
});

test("phone: a server from a tool says why that tool would keep it out, and its editor asks for the list again", async () => {
  const entries = ENTRIES.concat(server("tg-mcp", "terragrunt"), server("eks-mcp", "eksctl"));
  const stored = { work: Object.assign({}, STORED.work, { library: [pick("mcp", "eks-mcp"), pick("mcp", "tg-mcp")] }) };
  const p = await phone({ entries, stored });
  assert.deepStrictEqual(lines(p).slice(1, 4), ["[ ] grafana", "[x] tg-mcp -- Its tool terragrunt is not installed.", "[x] eks-mcp -- Its tool eksctl is installing."]);
  assert.ok(rowOf(p, "eks-mcp").querySelector(".lib-need").className.split(" ").includes("lib-busy"));
  assert.ok(!rowOf(p, "tg-mcp").querySelector(".lib-need").className.split(" ").includes("lib-busy"));
  const asked = p.lists;
  p.open("work");
  await p.flush();
  assert.strictEqual(p.lists, asked + 1);
});

test("libProblems words a server's tool only when the list is at hand, and keeps what else is wrong", () => {
  const tg = server("tg-mcp", "terragrunt");
  assert.deepStrictEqual(libProblems(tg, {}, [], ENTRIES).map((q) => [q.code, q.text]), [["tool_missing", "Its tool terragrunt is not installed."]]);
  assert.deepStrictEqual(libProblems(tg, {}, []), [], "no list: nothing is claimed");
  assert.deepStrictEqual(libProblems(tg, {}, [], []), []);
  const sentry = Object.assign({ provider: "sentry", provider_label: "Sentry" }, tg);
  assert.deepStrictEqual(libProblems(sentry, { tokens: [] }, [], ENTRIES).map((q) => q.code), ["tool_missing", "credential"]);
});

// ---------------------------------------------------------------------------------------------------------------------------
// A server left out for its tool: New session, a running session's rail and Access tab, and the phone's sheet.

test("a server left out for its tool is a line in New session, on the rail and in the sheet's model", () => {
  for (const [code, words] of [["tool_missing", "not installed yet"], ["tool_failed", "install failed"], ["tool_arch", "not available for this computer's processor"]]) {
    const d = { kind: "mcp", name: "tg-mcp", entry: "tg-mcp", code };
    const lib = { mcp: [], skills: [], left_out: [d] };
    assert.deepStrictEqual(reachRows(input(lib)).find((r) => r.id === "mcp").mcp.lines.map((l) => l.text), ["tg-mcp — " + words], code);
    assert.deepStrictEqual(reachSummary(input(lib)).filter((q) => q.tone === "warn").map((q) => q.t), ["1 MCP server left out"], code);
    assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [d] }).v, "tg-mcp — " + words, code);
    assert.deepStrictEqual(mcpLeftOutLines([d], null, "").lines.map((l) => l.text), ["tg-mcp — " + words], code);
  }
});

test("a left-out line of a code the page does not know says the server's words", () => {
  const words = "its tool kubectl is no longer in your Library";
  for (const kind of ["mcp", "tool", "folder", "skill"]) {
    const d = { kind, name: "k", code: "newer_code", reason: words };
    assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [d] }).v, "k — " + words, kind);
  }
  assert.strictEqual(mcpLeftOutLines([{ kind: "mcp", name: "k", code: "newer_code", reason: words }], null, "").lines[0].text, "k — " + words);
  assert.strictEqual(mcpLineText({ name: "k", code: "newer_code" }, false), "k — not available in this box", "no words from the server");
  assert.strictEqual(dropsRow({ bundle_drops: [{ kind: "mcp", name: "p", code: "plugin_server", reason: "engine words" }] }).v, "p — not available in this box", "a code with words of the page's own");
});

test("desktop.css and phone.css draw the installing line muted, not amber", () => {
  assert.match(read("desktop.css"), /#pfv \.lib-need\.lib-busy \{[^}]*color: var\(--muted\)/);
  assert.match(read("phone.css"), /#pf-lib-block \.lib-need\.lib-busy \{[^}]*color: var\(--muted\)/);
});
