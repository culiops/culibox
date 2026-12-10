"use strict";
// Task 21 (mocks D4 and P2): the New session "What it gets" box says what the Library adds and what it leaves out. reachRows and
// reachSummary run over the fixture of the mock (docs/handover/box/2026-12-10-library-mockups/inject.js, MCP_LINES); spawnLibFetch
// and renderSpawnReach run in a vm with no require, as the page runs them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { reachRows, reachSummary, reachLeftOut } = require("../static/spawnpreview.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// The mock's project: infra-prod, a sandbox AWS connection and the grafana token (its host is the one website on top of the list).
const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", aws_connections: ["sandbox"], tokens: ["grafana"], network: "allowlist", editable: true };
const META = { aws_connections: [{ name: "sandbox" }], static_tokens: [{ name: "grafana", hosts: [{ host: "grafana.example.com", port: 443 }] }] };
const TODAY = [{ name: "docs-kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true }];
const LIB = { mcp: ["grafana"], skills: ["pre-flight", "terraform-review"], left_out: [{ name: "sentry", code: "credential", provider: "Sentry" }] };
const input = (over) => Object.assign({ tier: "box", profile: PROFILE, meta: META, cwd: "~/infra", mcpRows: TODAY.concat(LIB.left_out), library: LIB }, over || {});
const text = (parts) => parts.map((p) => p.t).join(" · ");
const names = (m) => JSON.parse(JSON.stringify(m.mcp.lines.map((l) => l.name))); // a vm realm's array is not this realm's for deepStrictEqual
const row = (rows, id) => rows.find((r) => r.id === id);

test("D4: the summary reads library after websites and before the amber left-out word", () => {
  assert.strictEqual(text(reachSummary(input())), "AWS sandbox · token grafana · websites: built-in list + 1 · library: 1 MCP server, 2 skills · 2 MCP servers left out");
  const parts = reachSummary(input());
  assert.strictEqual(parts[parts.length - 1].tone, "warn");
  assert.strictEqual(parts.find((p) => /^library:/.test(p.t)).tone, undefined, "the library part is plain");
});

test("D4: the rows hold Library right after Websites, then the MCP row with both lines", () => {
  const rows = reachRows(input());
  const ids = rows.map((r) => r.id);
  assert.strictEqual(ids[ids.indexOf("websites") + 1], "library");
  assert.strictEqual(ids[ids.indexOf("library") + 1], "mcp");
  const lib = row(rows, "library");
  assert.strictEqual(lib.k, "Library");
  assert.strictEqual(lib.v, "MCP grafana · Skills pre-flight, terraform-review");
  const mcp = row(rows, "mcp");
  assert.deepStrictEqual(mcp.mcp.lines.map((l) => l.text), ["docs-kb — mcp.example-kb.com is not allowed", "sentry — needs a Sentry token"]);
  assert.deepStrictEqual(mcp.mcp.lines.map((l) => l.allow), [true, false], "Allow is offered for the host, never for the token");
  assert.strictEqual(mcp.project, "infra-prod");
});

test("a library with only skills, or only an MCP server, says only that; an empty library draws no part and no row", () => {
  assert.ok(text(reachSummary(input({ library: { mcp: [], skills: ["a"], left_out: [] } }))).includes("library: 1 skill"));
  assert.strictEqual(row(reachRows(input({ library: { mcp: ["grafana"], skills: [], left_out: [] } })), "library").v, "MCP grafana");
  for (const library of [{ mcp: [], skills: [], left_out: [] }, null, undefined]) {
    const x = input({ library, mcpRows: null });
    assert.ok(!text(reachSummary(x)).includes("library"), JSON.stringify(library));
    assert.strictEqual(row(reachRows(x), "library"), undefined);
  }
});

test("an unbound project with a credential left-out still gets the MCP row, with no Allow", () => {
  const bare = { name: "bare", runtime: "box", bin: "claude", editable: true };
  const x = input({ profile: bare, meta: {}, mcpRows: LIB.left_out, library: { mcp: [], skills: [], left_out: LIB.left_out } });
  const mcp = row(reachRows(x), "mcp");
  assert.ok(mcp, "the MCP row is there");
  assert.strictEqual(mcp.v, "sentry — needs a Sentry token");
  assert.ok(text(reachSummary(x)).endsWith("1 MCP server left out"));
  assert.strictEqual(row(reachRows(x), "library"), undefined, "nothing is on, so no Library row");
});

test("Host gets neither the Library row nor the summary part", () => {
  const x = input({ tier: "host" });
  assert.strictEqual(row(reachRows(x), "library"), undefined);
  assert.strictEqual(row(reachRows(x), "mcp"), undefined);
  assert.ok(!text(reachSummary(x)).includes("library"));
});

test("reachLeftOut: today's rows then the preview's left_out, one line per server and reason; either side alone; nothing is null", () => {
  assert.deepStrictEqual(reachLeftOut(TODAY, LIB).map((r) => r.name), ["docs-kb", "sentry"]);
  assert.deepStrictEqual(reachLeftOut(null, LIB).map((r) => r.name), ["sentry"]);
  assert.deepStrictEqual(reachLeftOut(TODAY, null).map((r) => r.name), ["docs-kb"]);
  assert.strictEqual(reachLeftOut(null, null), null);
  assert.strictEqual(reachLeftOut([], { mcp: ["g"], skills: [], left_out: [] }), null, "an empty answer says nothing");
  const dup = reachLeftOut([{ name: "sentry", code: "credential", provider: "Sentry" }], LIB);
  assert.strictEqual(dup.length, 1, "the same server for the same reason is one line");
  assert.strictEqual(reachLeftOut(null, { left_out: [{ name: "sentry", code: "credential" }, { name: "sentry", code: "token_choice" }] }).length, 2);
});

// ---- the page: spawnLibFetch and renderSpawnReach in a vm with no require ----------------------------------------------------

class Node {
  constructor(tag) { this.tag = tag; this.children = []; this.className = ""; this.hidden = false; this.dataset = {}; this.textContent = ""; }
  append(...cs) { for (const c of cs) this.children.push(typeof c === "string" ? Object.assign(new Node("#text"), { textContent: c }) : c); }
  appendChild(c) { this.children.push(c); return c; }
  replaceChildren(...cs) { this.children = []; this.append(...cs); }
}

function fnSrc(file, name) {
  const src = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(src);
  assert.ok(m, name + " is a top-level function of " + file);
  return src.slice(m.index, src.indexOf("\n}\n", m.index) + 2);
}

// A page that runs the real scripts (no require) and cuts renderSpawnReach and the library fetch out of spawnpanel.js; the paint
// is a stand-in that records the rows and the summary parts the real reachRows and reachSummary made.
function page(replies, over) {
  const calls = [];
  const painted = [];
  const reach = new Node("div");
  const ctx = vm.createContext(Object.assign({
    console, Object, Array, String, Number, Promise, Error, encodeURIComponent,
    window: { innerWidth: 1280 }, document: {},
    mobileActive: (w) => Number(w) <= 700,
    $: (id) => (id === "spawn-reach" ? reach : id === "spawn-account-row" ? { hidden: false } : id === "spawn-account" ? { value: ctx.account } : null),
    account: "", profile: PROFILE, tier: "box",
    currentProfile: () => ctx.profile,
    spawnGateInput: () => ({}), spawnBoxGate: () => ({ noLayer: false, blocked: false }), spawnReachNeedsBox: () => [],
    spawnWhere: () => ({ runtime: "box" }), spawnCurrentTier: () => ctx.tier, spawnCwdFor: () => "/home/u/infra", shortPath: (p) => p.replace("/home/u", "~"),
    spawnOwnLoginForReach: () => [], spawnPhoneGitRepo: () => "", tierPhoneConvertNow: () => false, tierConvertNow: () => false,
    spawnCopyPossible: () => false, tierPlannedProfile: () => null, tierGitRepo: () => "", tierGitNow: () => null,
    metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", accountsCache: [], awscEntries: META.aws_connections, stEntries: META.static_tokens,
    spawnCreds: null, bundleImports: [], spawnMCPFetch: () => ctx.today,
    today: null,
    api: (url) => { calls.push(url); return new Promise((resolve, reject) => replies.push({ url, resolve, reject })); },
    deadlineSignal: () => undefined,
    paintReachRows: (box, rows, opts) => painted.push({ rows, parts: opts && opts.summary ? opts.summary.parts : null }),
    reachNeedsYou: () => false, REACH_TITLE: "What it gets",
  }, over || {}));
  const files = ["fsops.js", "tier.js", "accessmodel.js", "librarymodel.js", "spawnpreview.js"];
  for (const f of files) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "no module system");
  const sp = read("spawnpanel.js");
  vm.runInContext(sp.match(/^const spawnLib = .*$/m)[0] + "\n" + ["spawnLibFetch", "spawnLibReset", "renderSpawnReach"].map((n) => fnSrc("spawnpanel.js", n)).join("\n"), ctx);
  ctx.spawnLibFetch = vm.runInContext("spawnLibFetch", ctx);
  ctx.spawnLibReset = vm.runInContext("spawnLibReset", ctx);
  return { ctx, calls, painted, last: () => painted[painted.length - 1] };
}
const tick = () => new Promise((r) => setImmediate(r));
const partsText = (p) => p.last().parts.map((x) => x.t).join(" · ");

test("renderSpawnReach asks the library preview once per project and account, then draws the Library row and the part", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, ["/api/profiles/infra-prod/library"], "one read for the pair, however often the box redraws");
  assert.strictEqual(row(p.last().rows, "library"), undefined, "nothing drawn before the answer");
  replies[0].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "MCP grafana · Skills pre-flight, terraform-review");
  assert.ok(partsText(p).includes("library: 1 MCP server, 2 skills"));
  assert.strictEqual(row(p.last().rows, "mcp").v, "sentry — needs a Sentry token");
  p.ctx.account = "a b";
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls[1], "/api/profiles/infra-prod/library?account=a%20b", "another account is another question");
});

test("the library's left-out lines are today's rows plus the preview's; an unbound project asks too and gets the preview's alone", async () => {
  const replies = [];
  const p = page(replies, { today: TODAY });
  p.ctx.renderSpawnReach();
  replies[0].resolve(LIB);
  await tick();
  assert.deepStrictEqual(names(row(p.last().rows, "mcp")), ["docs-kb", "sentry"]);
  assert.ok(partsText(p).endsWith("2 MCP servers left out"));
  const bare = page([], { today: TODAY, profile: { name: "bare", runtime: "box", bin: "claude", editable: true } });
  bare.ctx.renderSpawnReach();
  assert.deepStrictEqual(bare.calls, ["/api/profiles/bare/library"], "no credential is needed to ask");
});

test("Host asks nothing and draws neither", () => {
  const replies = [];
  const p = page(replies, { tier: "host" });
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, []);
  assert.strictEqual(row(p.last().rows, "library"), undefined);
});

test("a failed or malformed read leaves today's rows and draws no Library row; it is asked again once, and never loops", async () => {
  for (const fail of [(r) => r.reject(new Error("HTTP 404")), (r) => r.resolve(null), (r) => r.resolve([]), (r) => r.resolve({ nothing: 1 })]) {
    const replies = [];
    const p = page(replies, { today: TODAY });
    p.ctx.renderSpawnReach();
    fail(replies[0]);
    await tick();
    assert.strictEqual(p.painted.length, 1, "a failure does not redraw by itself");
    assert.strictEqual(row(p.last().rows, "library"), undefined);
    assert.deepStrictEqual(names(row(p.last().rows, "mcp")), ["docs-kb"], "today's MCP row is kept");
    p.ctx.renderSpawnReach();
    assert.strictEqual(replies.length, 2, "the next redraw asks once more");
    fail(replies[1]);
    await tick();
    p.ctx.renderSpawnReach();
    p.ctx.renderSpawnReach();
    assert.strictEqual(replies.length, 2, "one retry per pair per open");
    p.ctx.spawnLibReset();
    p.ctx.renderSpawnReach();
    assert.strictEqual(replies.length, 3, "a fresh open asks again");
  }
});

test("a reply for a pair no longer on screen, or one a reset voided, is dropped", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  p.ctx.profile = Object.assign({}, PROFILE, { name: "other" });
  p.ctx.renderSpawnReach();
  replies[0].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library"), undefined, "the late answer for infra-prod is not drawn on other");
  p.ctx.spawnLibReset();
  p.ctx.renderSpawnReach();
  replies[1].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library"), undefined, "a reset voids the read in flight");
  replies[2].resolve(LIB);
  await tick();
  assert.ok(row(p.last().rows, "library"));
});

test("spawnMCPReset also forgets the library answer (app.js calls only spawnMCPReset)", () => {
  const src = fnSrc("spawnpanel.js", "spawnMCPReset");
  assert.match(src, /typeof spawnLibReset === "function"/);
  const ctx = vm.createContext({ spawnLibReset: () => { ctx.reset = true; } });
  vm.runInContext(read("spawnpanel.js").match(/^const spawnMCP = .*$/m)[0] + "\n" + src, ctx);
  vm.runInContext("spawnMCPReset()", ctx);
  assert.strictEqual(ctx.reset, true);
});
