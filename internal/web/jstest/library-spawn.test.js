"use strict";
// Task 21 (mocks D4 and P2): the New session "What it gets" box says what the Library adds and what it leaves out. reachRows and
// reachSummary run over the fixture of the mock (docs/handover/box/2026-12-10-library-mockups/inject.js, MCP_LINES); spawnLibFetch
// and renderSpawnReach run in a vm with no require, as the page runs them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { reachRows, reachSummary, reachLeftOut, reachNeedsYou: reachNeedsYouOf } = require("../static/spawnpreview.js");
const { mcpLineText, mcpLeftOutLines, skillLeftOutWord } = require("../static/accessmodel.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// The mock's project: infra-prod, a sandbox AWS connection and the grafana token (its host is the one website on top of the list).
const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", aws_connections: ["sandbox"], tokens: ["grafana"], network: "allowlist", editable: true };
const META = { aws_connections: [{ name: "sandbox" }], static_tokens: [{ name: "grafana", hosts: [{ host: "grafana.example.com", port: 443 }] }] };
const TODAY = [{ name: "docs-kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true }];
const LIB = { mcp: [{ name: "grafana", entry: "grafana" }], skills: ["pre-flight", "terraform-review"], left_out: [{ name: "sentry", code: "credential", provider: "Sentry" }] };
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
  assert.strictEqual(row(reachRows(input({ library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [] } })), "library").v, "MCP grafana");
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

test("reachLeftOut keeps a server's host and port: the same name and code on two hosts shows both, and a library entry is never hidden behind a same-name row", () => {
  const two = reachLeftOut([{ name: "kb", host: "a.example.com", port: 443, code: "not_allowed" }, { name: "kb", host: "b.example.com", port: 443, code: "not_allowed" }], null);
  assert.deepStrictEqual(two.map((r) => r.host), ["a.example.com", "b.example.com"]);
  const ports = reachLeftOut([{ name: "kb", host: "a.example.com", port: 80, code: "port" }, { name: "kb", host: "a.example.com", port: 8080, code: "port" }], null);
  assert.strictEqual(ports.length, 2);
  const hidden = reachLeftOut([{ name: "kb", host: "a.example.com", code: "not_allowed" }], { left_out: [{ name: "kb", host: "b.example.com", code: "not_allowed", allowable: true }] });
  assert.deepStrictEqual(hidden.map((r) => r.host), ["a.example.com", "b.example.com"]);
  assert.strictEqual(reachLeftOut([{ name: "s", code: "credential", provider: "Sentry" }, { name: "s", code: "credential", provider: "Sentry" }], null).length, 1, "an identical row is one line");
  assert.strictEqual(reachLeftOut([{ name: "s", code: "credential", provider: "Sentry" }, { name: "s", code: "credential", provider: "Other" }], null).length, 2);
  assert.strictEqual(reachLeftOut([{ name: "s", code: "credential" }, { name: "s", code: "credential", host: "", port: 0, provider: "" }], null).length, 1, "missing is empty");
});

test("reachLeftOut: a server the library replaces (its name is in the loaded mcp list) is not listed from today's preview; a library entry that is itself left out stays", () => {
  const today = [{ name: "grafana", host: "mcp.mine.example.com", port: 443, code: "not_allowed", allowable: true }, { name: "docs-kb", host: "mcp.example-kb.com", port: 443, code: "not_allowed" }];
  const names = (r) => (r ? r.map((x) => x.name) : r);
  assert.deepStrictEqual(names(reachLeftOut(today, { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [] })), ["docs-kb"], "the user's grafana is replaced by the library's, so it is not shown");
  assert.strictEqual(reachLeftOut(today.slice(0, 1), { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [] }), null, "and not counted: nothing left");
  // the library's grafana is itself left out (not in the loaded list): both rows stay
  const both = reachLeftOut(today, { mcp: [], skills: [], left_out: [{ name: "grafana", kind: "mcp", code: "credential", provider: "Grafana" }] });
  assert.deepStrictEqual(names(both), ["grafana", "docs-kb", "grafana"]);
  // the library's own left-out rows are never filtered by the loaded list
  assert.deepStrictEqual(names(reachLeftOut(null, { mcp: [{ name: "x", entry: "x" }], left_out: [{ name: "x", code: "image" }] })), ["x"]);
  const x = input({ mcpRows: reachLeftOut(today, { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [] }), library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [] } });
  assert.ok(text(reachSummary(x)).endsWith("1 MCP server left out"), text(reachSummary(x)));
});

test("reachLeftOut: skill-kind entries are not MCP lines; a missing kind is an MCP server (an older server)", () => {
  const lib = { left_out: [{ name: "pf", kind: "skill", code: "host_skill" }, { name: "g", kind: "mcp", code: "image" }, { name: "h", code: "image" }] };
  assert.deepStrictEqual(reachLeftOut(null, lib).map((r) => r.name), ["g", "h"]);
});

test("R14 words: host_skill and not_in_library lines; the skill left-out word", () => {
  assert.strictEqual(mcpLineText({ name: "pf", code: "host_skill" }), "pf \u2014 your own Claude setup has a skill with this name");
  assert.strictEqual(mcpLineText({ name: "pf", code: "not_in_library" }), "pf \u2014 is not in the library");
  assert.strictEqual(skillLeftOutWord(1), "1 skill left out");
  assert.strictEqual(skillLeftOutWord(3), "3 skills left out");
});

const SKILLS_OUT = [{ name: "pre-flight", kind: "skill", code: "host_skill" }, { name: "old-one", kind: "skill", code: "not_in_library" }];
const withSkills = (over) => input(Object.assign({ library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: ["terraform-review"], left_out: LIB.left_out.map((e) => Object.assign({ kind: "mcp" }, e)).concat(SKILLS_OUT) } }, over || {}));

test("R14: skill-kind lines sit under the Library row, and the summary says N skills left out; the MCP row and word keep MCP lines only", () => {
  const x = withSkills();
  x.mcpRows = reachLeftOut(TODAY, x.library);
  const rows = reachRows(x);
  const lib = row(rows, "library");
  assert.strictEqual(lib.v, "MCP grafana · Skills terraform-review");
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.text), ["pre-flight \u2014 your own Claude setup has a skill with this name", "old-one \u2014 is not in the library"]);
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.allow), [false, false]);
  assert.deepStrictEqual(row(rows, "mcp").mcp.lines.map((l) => l.name), ["docs-kb", "sentry"], "no skill in the MCP row");
  assert.strictEqual(text(reachSummary(x)), "AWS sandbox · token grafana · websites: built-in list + 1 · library: 1 MCP server, 1 skill · 2 skills left out · 2 MCP servers left out");
  const sk = reachSummary(x).find((p) => p.t === "2 skills left out");
  assert.strictEqual(sk.tone, "warn");
  const one = withSkills({ library: { mcp: [], skills: [], left_out: [SKILLS_OUT[0]] } });
  one.mcpRows = null;
  assert.ok(text(reachSummary(one)).endsWith("1 skill left out"));
  assert.strictEqual(row(reachRows(one), "library").v, "", "only skills left out: the row holds the lines alone");
  assert.strictEqual(row(reachRows(one), "mcp"), undefined);
});

test("R14: a Host start gets no skill lines", () => {
  const x = withSkills({ tier: "host" });
  assert.strictEqual(row(reachRows(x), "library"), undefined);
  assert.ok(!text(reachSummary(x)).includes("skill"));
});

test("a skill-kind left_out reaches the Library row through renderSpawnReach", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].resolve({ mcp: [], skills: [], left_out: SKILLS_OUT });
  await tick();
  assert.strictEqual(row(p.last().rows, "library").libLines.lines.length, 2);
  assert.ok(partsText(p).endsWith("2 skills left out"));
  assert.strictEqual(row(p.last().rows, "mcp"), undefined, "skill lines do not make an MCP row");
});

test("the phone (innerWidth 390) gets the same Library row and summary part as the desktop", async () => {
  const got = [];
  for (const width of [1280, 390]) {
    const replies = [];
    const p = page(replies, { window: { innerWidth: width } });
    p.ctx.renderSpawnReach();
    replies[0].resolve(LIB);
    await tick();
    got.push({ lib: row(p.last().rows, "library"), part: p.last().parts.map((x) => x.t).find((t) => /^library:/.test(t)) });
  }
  assert.strictEqual(got[1].lib.v, "MCP grafana \u00b7 Skills pre-flight, terraform-review");
  assert.strictEqual(got[1].part, "library: 1 MCP server, 2 skills");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(got[1])), JSON.parse(JSON.stringify(got[0])));
});

test("reachLeftOut: today's rows then the preview's left_out, one line per server and reason; either side alone; nothing is null", () => {
  assert.deepStrictEqual(reachLeftOut(TODAY, LIB).map((r) => r.name), ["docs-kb", "sentry"]);
  assert.deepStrictEqual(reachLeftOut(null, LIB).map((r) => r.name), ["sentry"]);
  assert.deepStrictEqual(reachLeftOut(TODAY, null).map((r) => r.name), ["docs-kb"]);
  assert.strictEqual(reachLeftOut(null, null), null);
  assert.strictEqual(reachLeftOut([], { mcp: [{ name: "g", entry: "g" }], skills: [], left_out: [] }), null, "an empty answer says nothing");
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
  const timers = []; // {fn, ms, live}: nothing fires by itself
  const deadlines = []; // the limit each read was given
  const dialog = { open: true, handlers: [], addEventListener(ev, fn) { if (ev === "close") this.handlers.push(fn); } };
  const ctx = vm.createContext(Object.assign({
    console, Object, Array, String, Number, Promise, Error, encodeURIComponent,
    window: { innerWidth: 1280 }, document: {},
    mobileActive: (w) => Number(w) <= 700,
    setTimeout: (fn, ms) => timers.push({ fn, ms, live: true }), clearTimeout: (n) => { if (timers[n - 1]) timers[n - 1].live = false; },
    PENDING_DELAY_MS,
    $: (id) => (id === "spawn-reach" ? reach : id === "spawn-modal" ? dialog : id === "spawn-account-row" ? { hidden: false } : id === "spawn-account" ? { value: ctx.account } : null),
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
    deadlineSignal: (ms) => { deadlines.push(ms); },
    paintReachRows: (box, rows, opts) => painted.push({ rows, parts: opts && opts.summary ? opts.summary.parts : null }),
    reachNeedsYou: () => false, REACH_TITLE: "What it gets",
  }, over || {}));
  const files = ["fsops.js", "tier.js", "accessmodel.js", "librarymodel.js", "spawnpreview.js"];
  for (const f of files) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "no module system");
  const sp = read("spawnpanel.js");
  vm.runInContext(sp.match(/^const spawnLib = .*$/m)[0] + "\n" + ["spawnLibFetch", "spawnLibReset", "spawnLibHookClose", "renderSpawnReach"].map((n) => fnSrc("spawnpanel.js", n)).join("\n") + "\n" + sp.match(/^let spawnLibCloseHooked = .*$/m)[0], ctx);
  ctx.spawnLibFetch = vm.runInContext("spawnLibFetch", ctx);
  ctx.spawnLibReset = vm.runInContext("spawnLibReset", ctx);
  // wait: the delay of a slow line passes; every timer still armed for it fires, once.
  const wait = () => { for (const t of timers.filter((x) => x.live)) { t.live = false; assert.strictEqual(t.ms, PENDING_DELAY_MS); t.fn(); } };
  const close = () => { dialog.open = false; for (const fn of dialog.handlers) fn(); };
  return { ctx, calls, painted, deadlines, dialog, wait, close, armed: () => timers.filter((x) => x.live).length, last: () => painted[painted.length - 1] };
}
const tick = () => new Promise((r) => setImmediate(r));
const { PENDING_DELAY_MS } = require("../static/pending.js");
const partsText = (p) => p.last().parts.map((x) => x.t).join(" · ");
// The Library's line while there is no answer, and after none came.
const LOADING_ROW = { k: "Library", id: "library", v: "Loading the library…", tone: "muted" };
const LOADING_PART = { t: "library: loading…", tone: "muted" };
const UNREAD_ROW = { k: "Library", id: "library", v: "Could not read the library. Reopen to retry.", tone: "muted" };
const UNREAD_PART = { t: "library: not read", tone: "muted" };
const NOTHING = [null, null];
const waiting = (p) => JSON.parse(JSON.stringify([row(p.last().rows, "library"), p.last().parts.find((x) => x.tone === "muted")]));

test("renderSpawnReach asks the library preview once per project and account, then draws the Library row and the part", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, ["/api/profiles/infra-prod/library"], "one read for the pair, however often the box redraws");
  assert.deepStrictEqual(waiting(p), NOTHING, "nothing at once");
  p.wait();
  assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART], "one muted line while there is no answer");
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

test("a failed or malformed read is asked again at once, quietly, and then says it could not be read; it never loops", async () => {
  for (const fail of [(r) => r.reject(new Error("HTTP 404")), (r) => r.resolve(null), (r) => r.resolve([]), (r) => r.resolve({ nothing: 1 })]) {
    const replies = [];
    const p = page(replies, { today: TODAY });
    p.ctx.renderSpawnReach();
    p.wait();
    fail(replies[0]);
    await tick();
    assert.strictEqual(replies.length, 2, "one quiet retry, with no change in the form");
    assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART], "still being asked");
    fail(replies[1]);
    await tick();
    assert.deepStrictEqual(waiting(p), [UNREAD_ROW, UNREAD_PART]);
    assert.deepStrictEqual(names(row(p.last().rows, "mcp")), ["docs-kb"], "today's MCP row is kept");
    p.ctx.renderSpawnReach();
    p.ctx.renderSpawnReach();
    assert.strictEqual(replies.length, 2, "one retry per pair per open");
    assert.deepStrictEqual(waiting(p), [UNREAD_ROW, UNREAD_PART]);
    p.ctx.spawnLibReset();
    p.ctx.renderSpawnReach();
    assert.strictEqual(replies.length, 3, "a fresh open asks again");
    assert.deepStrictEqual(waiting(p), NOTHING, "and waits again before it says so");
    p.wait();
    assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART]);
  }
});

test("the quiet retry's answer draws the Library row as a first answer does", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("timeout"));
  await tick();
  replies[1].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "MCP grafana · Skills pre-flight, terraform-review");
  assert.strictEqual(row(p.last().rows, "library").tone, undefined);
  assert.ok(!partsText(p).includes(UNREAD_PART.t) && !partsText(p).includes(LOADING_PART.t), partsText(p));
});

test("another pair after a failed one is asked about, and says so, not what the last one said", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("timeout"));
  await tick();
  replies[1].reject(new Error("timeout"));
  await tick();
  p.ctx.account = "work";
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(waiting(p), NOTHING);
  p.wait();
  assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART]);
  p.ctx.account = "";
  p.ctx.renderSpawnReach();
  replies[3].reject(new Error("timeout"));
  await tick();
  assert.deepStrictEqual(waiting(p), [UNREAD_ROW, UNREAD_PART], "a pair that was retried once is not retried twice");
  assert.strictEqual(replies.length, 4);
});

test("the waiting and the unread line open nothing and are drawn muted, on the phone too", () => {
  const { reachRows, reachSummary, reachNeedsYou } = require("../static/spawnpreview.js");
  for (const libraryState of ["waiting", "failed"]) {
    for (const desktop of [true, false]) {
      const input = { tier: "box", desktop, profile: PROFILE, meta: {}, cwd: "~/infra", library: null, libraryState };
      const r = reachRows(input).find((x) => x.id === "library");
      assert.strictEqual(r.tone, "muted");
      assert.strictEqual(reachNeedsYou([r]), false);
      assert.strictEqual(reachSummary(input).filter((x) => x.tone === "muted").length, 1);
    }
    const host = { tier: "host", profile: PROFILE, meta: {}, cwd: "~/infra", library: null, libraryState };
    assert.strictEqual(reachRows(host).find((x) => x.id === "library"), undefined);
    assert.strictEqual(reachSummary(host).filter((x) => x.tone === "muted").length, 0);
  }
  for (const css of ["app.css", "desktop.css"]) {
    assert.match(read(css), /\.sr-row\.tone-muted \.sr-v \{ color: var\(--muted\); \}/, css);
    assert.match(read(css), /#spawn-reach \.reach-sum \.tone-muted \{ color: var\(--muted\); \}/, css);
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
  assert.deepStrictEqual(waiting(p), NOTHING, "the late answer for infra-prod is not drawn on other");
  p.ctx.spawnLibReset();
  p.ctx.renderSpawnReach();
  replies[1].resolve(LIB);
  await tick();
  assert.deepStrictEqual(waiting(p), NOTHING, "a reset voids the read in flight");
  replies[2].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "MCP grafana · Skills pre-flight, terraform-review");
});

test("a fast answer never shows the loading line, and leaves no timer behind", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.armed(), 1);
  replies[0].resolve(LIB);
  await tick();
  assert.strictEqual(p.armed(), 0);
  p.wait();
  assert.ok(p.painted.every((x) => !x.parts.some((q) => q.tone === "muted") && x.rows.every((r) => r.tone !== "muted")), "no paint held the line");
});

test("a read unanswered after the delay shows the line, and the quiet retry keeps it on screen", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.armed(), 1, "one timer for the read, however often the box redraws");
  const before = p.painted.length;
  p.wait();
  assert.strictEqual(p.painted.length, before + 1, "the delay redraws by itself");
  assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART]);
  replies[0].reject(new Error("timeout"));
  await tick();
  assert.strictEqual(replies.length, 2);
  assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART], "no blink while it is asked again");
  replies[1].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").tone, undefined);
});

test("a read that fails at once waits the delay again before the retry says it is loading", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("HTTP 500"));
  await tick();
  assert.deepStrictEqual(waiting(p), NOTHING);
  assert.strictEqual(p.armed(), 1, "the retry's own");
  p.wait();
  assert.deepStrictEqual(waiting(p), [LOADING_ROW, LOADING_PART]);
});

test("a newer read takes the timer of the one it replaces, and the mark does not come back with the old pair", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  p.wait();
  p.ctx.account = "work";
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.armed(), 1);
  assert.deepStrictEqual(waiting(p), NOTHING);
  p.ctx.account = "";
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.armed(), 1);
  assert.deepStrictEqual(waiting(p), NOTHING, "a new read of the first pair waits its own delay");
});

test("closing the dialog inside the delay renders nothing, then or later", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.spawnLibHookClose();
  p.ctx.spawnLibHookClose();
  assert.strictEqual(p.dialog.handlers.length, 1, "hooked once, however often the dialog opens");
  p.ctx.renderSpawnReach();
  const before = p.painted.length;
  p.close();
  assert.strictEqual(p.armed(), 0);
  p.wait();
  replies[0].resolve(LIB);
  await tick();
  assert.strictEqual(p.painted.length, before);
});

test("a close event that arrives when the dialog is open again leaves the new read alone", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.spawnLibHookClose();
  p.ctx.renderSpawnReach();
  for (const fn of p.dialog.handlers) fn(); // the event is queued: the dialog was reopened before it ran
  replies[0].resolve(LIB);
  await tick();
  assert.ok(row(p.last().rows, "library"));
});

test("the dialog's open hooks its close", () => {
  assert.match(fnSrc("spawnpanel.js", "spawnPanelOpen"), /spawnLibHookClose\(\);/);
});

// The real spawnPanelOpen over a page: the dialog is about to show (openDialog comes after it).
function openPanel(p) {
  Object.assign(p.ctx, { spawnSSOReset: () => {}, syncSpawnPreview: () => p.ctx.renderSpawnReach(), spawnCredsRefetch: () => {}, spawnPanelOn: () => false });
  vm.runInContext(fnSrc("spawnpanel.js", "spawnPanelOpen") + "\nspawnPanelOpen();", p.ctx);
  p.dialog.open = true;
}

test("a late redraw after the dialog closed sends nothing; opening again reads", async () => {
  const replies = [];
  const p = page(replies);
  p.dialog.open = false;
  openPanel(p);
  assert.strictEqual(replies.length, 1, "the first read starts before the dialog is open");
  p.close();
  p.ctx.renderSpawnReach(); // the answer of /api/credentials, after Esc
  assert.strictEqual(replies.length, 1, "nothing is asked for a closed dialog");
  assert.strictEqual(p.armed(), 0);
  assert.deepStrictEqual(waiting(p), NOTHING, "nor is it said to be loading");
  replies[0].reject(new Error("timeout"));
  await tick();
  assert.strictEqual(replies.length, 1, "and no retry");
  p.ctx.spawnLibReset();
  openPanel(p);
  assert.strictEqual(replies.length, 2);
  replies[1].resolve(LIB);
  await tick();
  assert.ok(row(p.last().rows, "library").v.startsWith("MCP grafana"));
});

test("the second read of a pair gets the longer limit, and so does a later one of that pair", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("timeout"));
  await tick();
  assert.deepStrictEqual(p.deadlines, [5000, 20000]);
  p.ctx.account = "work";
  p.ctx.renderSpawnReach();
  p.ctx.account = "";
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.deadlines, [5000, 20000, 5000, 20000], "another pair starts short; the one that was slow does not");
  p.ctx.spawnLibReset();
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.deadlines[4], 5000);
});

test("spawnMCPReset also forgets the library answer (app.js calls only spawnMCPReset)", () => {
  const src = fnSrc("spawnpanel.js", "spawnMCPReset");
  assert.match(src, /typeof spawnLibReset === "function"/);
  const ctx = vm.createContext({ spawnLibReset: () => { ctx.reset = true; } });
  vm.runInContext(read("spawnpanel.js").match(/^const spawnMCP = .*$/m)[0] + "\n" + src, ctx);
  vm.runInContext("spawnMCPReset()", ctx);
  assert.strictEqual(ctx.reset, true);
});

test("paintReachRows draws the Library value, then its skill lines through accMCPLines with no Allow, and the MCP row keeps its own", () => {
  const box = new Node("div");
  box.querySelectorAll = () => [];
  const drawn = [];
  const el = () => {
    const n = new Node("x");
    n.classList = { add() {} };
    n.setAttribute = () => {};
    return n;
  };
  const ctx = vm.createContext({
    console, Object, Array, Set, String,
    document: { createElement: (t) => Object.assign(el(), { tag: t }), createTextNode: (t) => Object.assign(new Node("#text"), { textContent: t }) },
    iconOf: () => "", ICON_REACH: {}, uiIcon: () => new Node("svg"),
    spawnPanelOn: () => false, spawnSSO: new Set(), closeDialog() {}, renderSpawnReach() {}, spawnMCP: { asked: null },
    accMCPLines: (m, project) => { const n = new Node("div"); n.className = "mcp-lines"; drawn.push({ lines: m.lines.map((l) => l.text), project }); return n; },
  });
  vm.runInContext(fnSrc("spawnpanel.js", "spawnPanelEl") + "\n" + fnSrc("spawnpanel.js", "paintReachRows"), ctx);
  const x = withSkills();
  x.mcpRows = reachLeftOut(TODAY, x.library);
  ctx.paintReachRows(box, reachRows(x), {});
  const grid = box.children[0];
  const lib = grid.children.find((r) => r.children[0].children.some((c) => c.textContent === "Library" || c.tag === "#text" && c.textContent === "Library"));
  assert.ok(lib, "the Library row is drawn");
  const v = lib.children[1];
  assert.strictEqual(v.children[0].textContent, "MCP grafana · Skills terraform-review");
  assert.strictEqual(v.children[1].className, "mcp-lines");
  assert.deepStrictEqual(drawn.map((d) => d.lines.length), [2, 2], "the Library's two skill lines, then the MCP row's two");
  assert.ok(drawn[0].lines[0].includes("your own Claude setup has a skill with this name"));
});

test("#448: two servers of one entry are two rows by server name, and a stale or choose row has Choose tokens", () => {
  const library = {
    mcp: [{ name: "sentry-prod", entry: "sentry" }, { name: "sentry-staging", entry: "sentry" }, { name: "grafana", entry: "grafana" }],
    skills: [],
    left_out: [
      { name: "sentry-old", entry: "sentry", kind: "mcp", code: "token_stale", provider: "Sentry" },
      { name: "kb-bearer", entry: "kb-bearer", kind: "mcp", code: "token_choice" },
    ],
  };
  const x = input({ library, mcpRows: reachLeftOut(null, library) });
  const rows = reachRows(x);
  assert.strictEqual(row(rows, "library").v, "MCP sentry-prod, sentry-staging, grafana", "one name per server, not per entry");
  assert.ok(text(reachSummary(x)).includes("library: 3 MCP servers"), text(reachSummary(x)));
  const mcp = row(rows, "mcp");
  assert.deepStrictEqual(mcp.mcp.lines.map((l) => l.text), ["sentry-old — a chosen token is no longer in this project", "kb-bearer — choose which tokens it uses"]);
  assert.deepStrictEqual(mcp.mcp.lines.map((l) => l.chooseTokens), ["Choose tokens", "Choose tokens"], "a stale row and a choose row both open the ticks");
  assert.strictEqual(mcp.project, "infra-prod", "the action opens this project's Library block");
  // A user's own server the library replaces: a server of the entry is in the loaded list by its server name.
  const mine = reachLeftOut([{ name: "sentry-prod", host: "h.example.com", port: 443, code: "not_allowed" }], library);
  assert.deepStrictEqual(mine.map((r) => r.name), ["sentry-old", "kb-bearer"], "the library's sentry-prod replaces the user's");
  // Two stale servers of one entry are two rows, not one.
  const two = reachLeftOut(null, { left_out: [{ name: "sentry-a", entry: "sentry", code: "token_stale" }, { name: "sentry-b", entry: "sentry", code: "token_stale" }] });
  assert.deepStrictEqual(two.map((r) => r.name), ["sentry-a", "sentry-b"]);
});

test("a plugin in the preview reaches the page: the Library row names it, the summary counts it, its left-out server is a Library line", async () => {
  const replies = [];
  const p = page(replies);
  p.ctx.renderSpawnReach();
  replies[0].resolve({
    mcp: [{ name: "grafana", entry: "grafana" }, { name: "plugin_deploy-tools_ci", entry: "deploy-tools", plugin: true }], skills: [], plugins: ["deploy-tools"],
    left_out: [{ name: "deploy-tools/logs", entry: "deploy-tools", kind: "plugin", code: "plugin_token", host: "logs.acme.example" }],
  });
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "MCP grafana · Plugins deploy-tools");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(row(p.last().rows, "library").libLines.lines.map((l) => l.text))), ["deploy-tools/logs — needs a token for logs.acme.example; add it on its own in the Library"]);
  assert.ok(partsText(p).includes("library: 1 MCP server, 1 plugin"), partsText(p));
  assert.ok(partsText(p).endsWith("1 plugin part left out"), partsText(p));
  assert.strictEqual(row(p.last().rows, "mcp"), undefined, "a plugin's line is not an MCP row");
});

// ---- Library slice 2 Part B (mock B4, B4c; Q6, N3; R16, R31) ------------------------------------------------------------------------
// The account's own skills, MCP servers and plugins its boxes no longer get (the preview's not_carried counts, sent only for an account
// the record names) are plain lines under the Library row, in the Library's order; the closed line ends with their sum in amber.
const AM = require("../static/accessmodel.js");
const NC = { skills: 3, mcp: 1, plugins: 16 };
// The approved words, typed from the list (progress.md "Words (approved, verbatim)"), not read from the code.
const Q6 = {
  skills: "3 of your own skills no longer come along. Add them in Settings, Library, Add from this machine.",
  mcp: "1 of your own MCP server no longer comes along. Add it in Settings, Library, Add from this machine.",
  plugins: "16 of your own plugins no longer come along. Add them in Settings, Library, Add from this machine.",
  skillsPhone: "3 of your own skills no longer come along. Add them on a computer in Settings, Library, Add from this machine.",
  mcpPhone: "1 of your own MCP server no longer comes along. Add it on a computer in Settings, Library, Add from this machine.",
};

test("Q6 words: plural and singular, desktop and phone, one line per kind with a count, skills then MCP servers then plugins", () => {
  const texts = (c, d) => JSON.parse(JSON.stringify(AM.notCarriedLines(c, d).map((l) => l.text)));
  assert.deepStrictEqual(texts(NC, true), [Q6.skills, Q6.mcp, Q6.plugins]);
  assert.deepStrictEqual(texts({ skills: 3, mcp: 1, plugins: 0 }, false), [Q6.skillsPhone, Q6.mcpPhone]);
  assert.deepStrictEqual(texts({ skills: 1, mcp: 2, plugins: 1 }, true), [
    "1 of your own skill no longer comes along. Add it in Settings, Library, Add from this machine.",
    "2 of your own MCP servers no longer come along. Add them in Settings, Library, Add from this machine.",
    "1 of your own plugin no longer comes along. Add it in Settings, Library, Add from this machine.",
  ]);
  assert.deepStrictEqual(texts({ plugins: 2 }, false), ["2 of your own plugins no longer come along. Add them on a computer in Settings, Library, Add from this machine."]);
  // Nothing to say: no counts, zeros, or values that are not counts.
  for (const c of [null, undefined, {}, { skills: 0, mcp: 0, plugins: 0 }, { skills: -1, mcp: "2", plugins: NaN }]) assert.deepStrictEqual(AM.notCarriedLines(c, true), [], JSON.stringify(c));
  assert.deepStrictEqual(AM.notCarriedLines(NC, true).map((l) => [l.name, l.code, l.allow]), [["skills", "not_carried", undefined], ["mcp", "not_carried", undefined], ["plugins", "not_carried", undefined]], "never an Allow");
  assert.strictEqual(AM.notCarriedSum(NC), "20 of your own no longer come along");
  assert.strictEqual(AM.notCarriedSum({ skills: 1 }), "1 of your own no longer come along");
  assert.strictEqual(AM.notCarriedSum({ skills: 0 }), "");
  assert.strictEqual(AM.notCarriedSum(null), "");
});

test("Q6 lines sit under the Library row after its left-out lines, plain; the row is not amber; the phone gets its words", () => {
  const lib = (desktop) => row(reachRows(withSkills({ desktop, library: Object.assign({}, withSkills().library, { not_carried: { skills: 3, mcp: 1, plugins: 0 } }) })), "library");
  const d = lib(true);
  assert.strictEqual(d.v, "MCP grafana · Skills terraform-review", "the picks are still the value");
  assert.strictEqual(d.tone, undefined, "plain, not amber");
  assert.deepStrictEqual(d.libLines.lines.map((l) => l.text).slice(2), [Q6.skills, Q6.mcp], "after the two skill lines");
  assert.deepStrictEqual(lib(false).libLines.lines.map((l) => l.text).slice(2), [Q6.skillsPhone, Q6.mcpPhone]);
  assert.strictEqual(reachNeedsYouOf(reachRows(input({ desktop: true, mcpRows: null, library: { mcp: [], skills: [], left_out: [], not_carried: NC } }))), false, "the lines alone never open the box");
});

test("R16: the counts alone make the Library row, valued Nothing turned on; zero counts or Host make none", () => {
  const PV = require("../static/profileview.js");
  const x = (not_carried, over) => input(Object.assign({ desktop: true, mcpRows: null, library: { mcp: [], skills: [], left_out: [], not_carried } }, over || {}));
  const r = row(reachRows(x({ skills: 0, mcp: 0, plugins: 2 })), "library");
  assert.strictEqual(PV.PFV_LIB_NOTHING_ON, "Nothing turned on");
  assert.strictEqual(r.v, "Nothing turned on");
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.text), ["2 of your own plugins no longer come along. Add them in Settings, Library, Add from this machine."]);
  assert.strictEqual(row(reachRows(x({ skills: 0, mcp: 0, plugins: 0 })), "library"), undefined, "the lines go away by themselves at 0");
  assert.strictEqual(row(reachRows(x(null)), "library"), undefined, "an account the record does not name");
  assert.strictEqual(row(reachRows(x(NC, { tier: "host" })), "library"), undefined, "Host gets everything of its own: no line");
  assert.ok(!text(reachSummary(x(NC, { tier: "host" }))).includes("no longer"));
});

test("N3: the closed line ends with the sum in amber while it is above 0", () => {
  const parts = reachSummary(input({ desktop: true, library: Object.assign({}, LIB, { not_carried: NC }) }));
  assert.deepStrictEqual(JSON.parse(JSON.stringify(parts[parts.length - 1])), { t: "20 of your own no longer come along", tone: "warn", closed: true });
  assert.strictEqual(text(parts), "AWS sandbox · token grafana · websites: built-in list + 1 · library: 1 MCP server, 2 skills · 2 MCP servers left out · 20 of your own no longer come along");
  const only = reachSummary(input({ mcpRows: null, library: { mcp: [], skills: [], left_out: [], not_carried: { plugins: 1 } } }));
  assert.deepStrictEqual(JSON.parse(JSON.stringify(only[only.length - 1])), { t: "1 of your own no longer come along", tone: "warn", closed: true });
  assert.ok(!text(reachSummary(input({ library: Object.assign({}, LIB, { not_carried: { skills: 0, mcp: 0, plugins: 0 } }) }))).includes("no longer"));
});

test("renderSpawnReach keeps the preview's not_carried (spawnpanel.js rebuilds the reply) and draws the lines, desktop and phone words", async () => {
  for (const [width, want] of [[1280, [Q6.skills, Q6.mcp, Q6.plugins]], [390, [Q6.skillsPhone, Q6.mcpPhone, Q6.plugins.replace("Add them in", "Add them on a computer in")]]]) {
    const replies = [];
    const p = page(replies, { window: { innerWidth: width } });
    new vm.Script(read("profileview.js"), { filename: "profileview.js" }).runInContext(p.ctx); // the page's "Nothing turned on", by bare name
    p.ctx.renderSpawnReach();
    replies[0].resolve({ mcp: [], skills: [], left_out: [], not_carried: NC });
    await tick();
    const lib = row(p.last().rows, "library");
    assert.strictEqual(lib.v, "Nothing turned on", "no picks: R16's value");
    assert.deepStrictEqual(JSON.parse(JSON.stringify(lib.libLines.lines.map((l) => l.text))), want, String(width));
    assert.ok(partsText(p).endsWith("20 of your own no longer come along"), partsText(p));
  }
});

// ---- Library slice 2 Part B rework (host review, RW1-RW5) ----------------------------------------------------------------------------
// The recorded items "Add from this machine" cannot add (a server that starts a program, a skill linked into a refused place, ...) no
// longer vanish: one more line, after the Q6 lines, counts every kind of them together (RW2); without a Q6 line above it the line drops
// "more". N3 counts both groups (RW3). The words are drafts for the founder (RW4), typed here from the brief, not read from the code.
const BLOCKED = {
  many: "3 more of your own items no longer come along and cannot be added yet. Settings, Library, Add from this machine says why.",
  one: "1 more of your own items no longer comes along and cannot be added yet. Settings, Library, Add from this machine says why.",
  manyPhone: "3 more of your own items no longer come along and cannot be added yet. On a computer, Settings, Library, Add from this machine says why.",
  onePhone: "1 more of your own items no longer comes along and cannot be added yet. On a computer, Settings, Library, Add from this machine says why.",
  manyAlone: "3 of your own items no longer come along and cannot be added yet. Settings, Library, Add from this machine says why.",
  oneAlone: "1 of your own items no longer comes along and cannot be added yet. Settings, Library, Add from this machine says why.",
  manyAlonePhone: "3 of your own items no longer come along and cannot be added yet. On a computer, Settings, Library, Add from this machine says why.",
  oneAlonePhone: "1 of your own items no longer comes along and cannot be added yet. On a computer, Settings, Library, Add from this machine says why.",
};
const NCB = Object.assign({}, NC, { skills_blocked: 1, mcp_blocked: 1, plugins_blocked: 1 });

test("RW2/RW4: one line for the items that cannot be added, after the Q6 lines; singular and plural, desktop and phone, with and without Q6 above", () => {
  const texts = (c, d) => JSON.parse(JSON.stringify(AM.notCarriedLines(c, d).map((l) => l.text)));
  // Three Q6 lines and the new one, its count the sum of the three kinds.
  assert.deepStrictEqual(texts(NCB, true), [Q6.skills, Q6.mcp, Q6.plugins, BLOCKED.many]);
  assert.deepStrictEqual(texts(NCB, false).slice(3), [BLOCKED.manyPhone]);
  assert.deepStrictEqual(texts({ skills: 3, mcp_blocked: 1 }, true), [Q6.skills, BLOCKED.one]);
  assert.deepStrictEqual(texts({ skills: 3, mcp_blocked: 1 }, false), [Q6.skillsPhone, BLOCKED.onePhone]);
  // Only the new line: no "more".
  assert.deepStrictEqual(texts({ skills_blocked: 2, plugins_blocked: 1 }, true), [BLOCKED.manyAlone]);
  assert.deepStrictEqual(texts({ skills_blocked: 2, plugins_blocked: 1 }, false), [BLOCKED.manyAlonePhone]);
  assert.deepStrictEqual(texts({ mcp: 0, plugins_blocked: 1 }, true), [BLOCKED.oneAlone]);
  assert.deepStrictEqual(texts({ mcp: 0, plugins_blocked: 1 }, false), [BLOCKED.oneAlonePhone]);
  // Not counts: no line.
  for (const c of [{ skills_blocked: 0 }, { skills_blocked: -1, mcp_blocked: "2", plugins_blocked: NaN }]) assert.deepStrictEqual(AM.notCarriedLines(c, true), [], JSON.stringify(c));
  const last = AM.notCarriedLines(NCB, true)[3];
  assert.deepStrictEqual([last.code, last.allow], ["not_carried", undefined], "plain, never an Allow");
  // The Q6 lines keep their approved words whatever the new counts say.
  assert.deepStrictEqual(texts(Object.assign({ skills_blocked: 5 }, { skills: 1, mcp: 2, plugins: 1 }), true).slice(0, 3), [
    "1 of your own skill no longer comes along. Add it in Settings, Library, Add from this machine.",
    "2 of your own MCP servers no longer come along. Add them in Settings, Library, Add from this machine.",
    "1 of your own plugin no longer comes along. Add it in Settings, Library, Add from this machine.",
  ]);
});

test("RW3: N3 counts the items that can be added and those that cannot; the new line alone makes the row and N3", () => {
  assert.strictEqual(AM.notCarriedSum(NCB), "23 of your own no longer come along");
  assert.strictEqual(AM.notCarriedSum({ mcp_blocked: 1 }), "1 of your own no longer come along");
  assert.strictEqual(AM.notCarriedSum({ mcp_blocked: 0, skills: 0 }), "");
  const x = (not_carried) => input({ desktop: true, mcpRows: null, library: { mcp: [], skills: [], left_out: [], not_carried } });
  const r = row(reachRows(x({ skills: 0, mcp_blocked: 2, plugins_blocked: 1 })), "library");
  assert.strictEqual(r.v, "Nothing turned on");
  assert.deepStrictEqual(r.libLines.lines.map((l) => l.text), [BLOCKED.manyAlone]);
  const only = reachSummary(x({ mcp_blocked: 2, plugins_blocked: 1 }));
  assert.deepStrictEqual(JSON.parse(JSON.stringify(only[only.length - 1])), { t: "3 of your own no longer come along", tone: "warn", closed: true });
  assert.strictEqual(reachNeedsYouOf(reachRows(x(NCB))), false, "the lines alone never open the box");
  assert.strictEqual(row(reachRows(Object.assign(x(NCB), { tier: "host" })), "library"), undefined, "Host: no line");
});

test("renderSpawnReach draws the new line from the preview's *_blocked counts, desktop and phone words", async () => {
  for (const [width, want] of [[1280, [Q6.skills, Q6.mcp, Q6.plugins, BLOCKED.many]], [390, [Q6.skillsPhone, Q6.mcpPhone, Q6.plugins.replace("Add them in", "Add them on a computer in"), BLOCKED.manyPhone]]]) {
    const replies = [];
    const p = page(replies, { window: { innerWidth: width } });
    new vm.Script(read("profileview.js"), { filename: "profileview.js" }).runInContext(p.ctx);
    p.ctx.renderSpawnReach();
    replies[0].resolve({ mcp: [], skills: [], left_out: [], not_carried: NCB });
    await tick();
    const lib = row(p.last().rows, "library");
    assert.deepStrictEqual(JSON.parse(JSON.stringify(lib.libLines.lines.map((l) => l.text))), want, String(width));
    assert.ok(partsText(p).endsWith("23 of your own no longer come along"), partsText(p));
  }
});

// ---- B5b fix round 1 -----------------------------------------------------------------------------------------------------------------
// The CLAUDE.md imports ride the config bundle, which a box gets only when its account brings the personal config (session.go gates
// both on the account's tick): the Imports row follows the account on screen, the default's tick included (a new install's is off).
test("the Imports row follows the chosen account's tick: default ticked and unticked, a named account ticked and unticked", () => {
  const imports = (chosen, accounts, prof) => !!row(reachRows(input({ bundleImports: true, chosen, accounts, profile: prof || PROFILE, mcpRows: null })), "imports");
  const on = [{ name: "default", default: true, inherit_personal: true }, { name: "work", inherit_personal: true }, { name: "side" }];
  const off = [{ name: "default", default: true }, { name: "work", inherit_personal: true }, { name: "side" }];
  assert.strictEqual(imports(undefined, on), true, "default ticked");
  assert.strictEqual(imports("default", on), true);
  assert.strictEqual(imports(undefined, off), false, "default unticked (a new install): no false Imports line");
  assert.strictEqual(imports("default", off), false);
  assert.strictEqual(imports("work", off), true, "a named account ticked");
  assert.strictEqual(imports("side", on), false, "a named account unticked");
  assert.strictEqual(imports(undefined, off, Object.assign({}, PROFILE, { account: "work" })), true, "nothing chosen: the project's pin");
  assert.strictEqual(imports("side", on, Object.assign({}, PROFILE, { account: "work" })), false, "the account on screen wins over the pin");
  assert.strictEqual(imports("default", on, Object.assign({}, PROFILE, { imports_off: true })), false, "imports off");
  assert.strictEqual(imports("ghost", on), true, "an account the list lacks is not assumed to refuse (importsmodel.js' rule)");
  assert.strictEqual(!!row(reachRows(input({ bundleImports: false, accounts: on, mcpRows: null })), "imports"), false, "no imports on this instance");
});

// N3 is the closed line's (mock B4c); the open box (mock B4) says it in its lines, so the part is marked closed and drawn only then.
test("N3 is drawn only while the box is closed: hidden when it opens, shown again when it closes", () => {
  const parts = reachSummary(input({ desktop: true, library: Object.assign({}, LIB, { not_carried: NC }) }));
  assert.strictEqual(parts[parts.length - 1].closed, true, "N3 is marked closed");
  assert.ok(parts.slice(0, -1).every((p) => p.closed === undefined), "no other part is");
  const mk = (tag) => {
    const n = new Node(tag);
    const attrs = {};
    n.classList = { add() {} };
    n.setAttribute = (k, v) => { attrs[k] = String(v); };
    n.getAttribute = (k) => (k in attrs ? attrs[k] : null);
    return n;
  };
  const paint = (open) => {
    const box = mk("div");
    box.querySelectorAll = () => [];
    const ctx = vm.createContext({
      console, Object, Array, Set, String,
      document: { createElement: (t) => mk(t), createTextNode: (t) => Object.assign(new Node("#text"), { textContent: t }) },
      iconOf: () => "", ICON_REACH: {}, uiIcon: () => new Node("svg"), REACH_TITLE: "What it gets",
      spawnPanelOn: () => false, spawnSSO: new Set(), closeDialog() {}, renderSpawnReach() {}, spawnMCP: { asked: null },
      accMCPLines: () => mk("div"),
    });
    vm.runInContext(fnSrc("spawnpanel.js", "spawnPanelEl") + "\n" + fnSrc("spawnpanel.js", "paintReachRows"), ctx);
    ctx.paintReachRows(box, [], { summary: { parts, open, onToggle() {} } });
    const btn = box.children[0];
    const wraps = btn.children.filter((c) => c.className === "reach-closed");
    return { btn, wraps };
  };
  const shown = (w) => !w.hidden;
  const closed = paint(false);
  assert.strictEqual(closed.wraps.length, 1, "one closed-only span");
  assert.deepStrictEqual(closed.wraps[0].children.map((c) => c.textContent), [" · ", "20 of your own no longer come along"], "the separator and the amber part");
  assert.strictEqual(closed.wraps[0].children[1].className, "tone-warn");
  assert.strictEqual(shown(closed.wraps[0]), true, "closed: shown");
  closed.btn.onclick();
  assert.strictEqual(shown(closed.wraps[0]), false, "opened by a click: hidden");
  closed.btn.onclick();
  assert.strictEqual(shown(closed.wraps[0]), true, "closed again: shown");
  const open = paint(true);
  assert.strictEqual(shown(open.wraps[0]), false, "drawn open: hidden");
  // The other parts are drawn as before, outside the span.
  assert.ok(open.btn.children.some((c) => c.textContent === "2 MCP servers left out"));
});

// ---- #485: Library skills on Host --------------------------------------------------------------------------------------------------
// GET /api/profiles/<name>/library?tier=host answers {mcp: [], skills, skill_calls, left_out}. The page draws each skill by the call
// name the server gives it, and every left-out entry with its words.
const HOST_PICKS = [{ kind: "skill", name: "pdf" }, { kind: "mcp", name: "grafana" }, { kind: "tool", name: "kubectl" }];
const HOST_PROJECT = Object.assign({}, PROFILE, { runtime: "host", runtime_asked: "host", library: HOST_PICKS });
const HOST_REPLY = {
  mcp: [], skills: ["pdf", "docx"], skill_calls: { pdf: "/lib-x:pdf", docx: "/lib-x:docx" },
  left_out: [
    { name: "x", entry: "x", kind: "skill", code: "acts_alone", reason: "hooks" },
    { name: "grafana", entry: "grafana", kind: "mcp", code: "needs_box" },
    { name: "deploy", entry: "deploy", kind: "plugin", code: "needs_box" },
    { name: "kubectl", entry: "kubectl", kind: "tool", code: "needs_box" },
  ],
};
const HOST_LINES = [
  "x \u2014 it can run commands without the agent deciding to (hooks). Start in a box to use it",
  "Box sessions only: grafana, deploy, kubectl",
];
const hostLib = (over) => Object.assign({ tier: "host" }, HOST_REPLY, over || {});
const hostInput = (over) => input(Object.assign({ tier: "host", profile: HOST_PROJECT, mcpRows: null, library: hostLib() }, over || {}));
const linesOf = (r) => JSON.parse(JSON.stringify(r.libLines.lines.map((l) => l.text)));

test("#485: on Host the Library row lists each skill by its call name, then what was left out; box-only entries are one line", () => {
  const rows = reachRows(hostInput());
  const ids = rows.map((r) => r.id);
  assert.strictEqual(ids[ids.indexOf("websites") + 1], "library");
  const lib = row(rows, "library");
  assert.strictEqual(lib.v, "Skills /lib-x:pdf, /lib-x:docx");
  assert.deepStrictEqual(linesOf(lib), HOST_LINES);
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.allow), [false, false]);
  assert.strictEqual(row(rows, "mcp"), undefined, "Host has no MCP row: a left-out entry is said under Library");
  const parts = reachSummary(hostInput());
  assert.deepStrictEqual(parts.slice(-3).map((p) => [p.t, p.tone]), [["library: 2 skills", undefined], ["1 skill left out", "warn"], ["3 library entries left out", "warn"]]);
});

test("#485: a skill with no call name is shown by its name; only left-out entries still make the row", () => {
  assert.strictEqual(row(reachRows(hostInput({ library: hostLib({ skill_calls: {}, left_out: [] }) })), "library").v, "Skills pdf, docx");
  const only = hostInput({ library: hostLib({ skills: [], skill_calls: {}, left_out: [HOST_REPLY.left_out[1]] }) });
  const lib = row(reachRows(only), "library");
  assert.strictEqual(lib.v, "");
  assert.deepStrictEqual(linesOf(lib), ["grafana \u2014 works in box sessions only"]);
  assert.strictEqual(reachSummary(only).slice(-1)[0].t, "1 library entry left out");
});

test("#485: a Box answer is never drawn for Host, nor a Host answer for Box", () => {
  const boxAnswerOnHost = hostInput({ library: LIB });
  assert.strictEqual(row(reachRows(boxAnswerOnHost), "library"), undefined);
  assert.ok(!text(reachSummary(boxAnswerOnHost)).includes("library"));
  const hostAnswerOnBox = input({ mcpRows: null, library: hostLib() });
  assert.strictEqual(row(reachRows(hostAnswerOnBox), "library"), undefined);
  assert.strictEqual(row(reachRows(hostAnswerOnBox), "mcp"), undefined);
  assert.ok(!text(reachSummary(hostAnswerOnBox)).includes("library"));
});

test("#485: a failed or slow Host read says so only for a project with Library entries", () => {
  for (const libraryState of ["waiting", "failed"]) {
    const x = hostInput({ library: null, libraryState });
    assert.strictEqual(row(reachRows(x), "library").tone, "muted", libraryState);
    assert.strictEqual(reachSummary(x).filter((p) => p.tone === "muted").length, 1);
    for (const library of [undefined, []]) {
      const none = hostInput({ library: null, libraryState, profile: Object.assign({}, HOST_PROJECT, { library }) });
      assert.strictEqual(row(reachRows(none), "library"), undefined);
      assert.strictEqual(reachSummary(none).filter((p) => p.tone === "muted").length, 0);
    }
  }
});

test("#485: renderSpawnReach reads a Host project's preview with tier=host and draws it", async () => {
  const replies = [];
  const p = page(replies, { tier: "host", profile: HOST_PROJECT, today: TODAY });
  p.ctx.renderSpawnReach();
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, ["/api/profiles/infra-prod/library?tier=host"]);
  replies[0].resolve(HOST_REPLY);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "Skills /lib-x:pdf, /lib-x:docx");
  assert.deepStrictEqual(linesOf(row(p.last().rows, "library")), HOST_LINES);
  assert.strictEqual(row(p.last().rows, "mcp"), undefined);
  p.ctx.account = "a b";
  p.ctx.renderSpawnReach();
  assert.strictEqual(p.calls[1], "/api/profiles/infra-prod/library?account=a%20b&tier=host");
});

test("#485: a Host project with no Library entry asks nothing and looks as before, whatever an earlier read left behind", async () => {
  const replies = [];
  const p = page(replies, { tier: "host", profile: Object.assign({}, HOST_PROJECT, { library: [] }) });
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, []);
  assert.strictEqual(p.armed(), 0);
  assert.strictEqual(row(p.last().rows, "library"), undefined);
  p.ctx.tier = "box";
  p.ctx.renderSpawnReach();
  replies[0].reject(new Error("x"));
  await tick();
  replies[1].reject(new Error("x"));
  await tick();
  assert.strictEqual(row(p.last().rows, "library").tone, "muted", "the Box read failed");
  p.ctx.tier = "host";
  p.ctx.renderSpawnReach();
  assert.strictEqual(row(p.last().rows, "library"), undefined);
  assert.ok(!partsText(p).includes("library"), partsText(p));
});

test("#485: a switch of tier asks again, and a late answer of the other tier is dropped", async () => {
  const replies = [];
  const p = page(replies, { profile: HOST_PROJECT });
  p.ctx.renderSpawnReach(); // Box
  p.ctx.tier = "host";
  p.ctx.renderSpawnReach();
  assert.deepStrictEqual(p.calls, ["/api/profiles/infra-prod/library", "/api/profiles/infra-prod/library?tier=host"]);
  replies[0].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library"), undefined, "the late Box answer is not drawn for Host");
  replies[1].resolve(HOST_REPLY);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "Skills /lib-x:pdf, /lib-x:docx");
  p.ctx.tier = "box";
  p.ctx.renderSpawnReach();
  assert.strictEqual(row(p.last().rows, "library"), undefined, "the Host answer is not drawn for Box");
  p.ctx.tier = "host";
  p.ctx.renderSpawnReach(); // back to Host before the Box answer
  replies[2].resolve(LIB);
  await tick();
  assert.strictEqual(row(p.last().rows, "library"), undefined);
  replies[3].resolve(HOST_REPLY);
  await tick();
  assert.strictEqual(row(p.last().rows, "library").v, "Skills /lib-x:pdf, /lib-x:docx");
});
