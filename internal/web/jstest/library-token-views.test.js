"use strict";
// Library 1b Task 11: the project and New session show which host CuliBox reaches for a box (mocks B3, B4, B5, PB1).
//   - libProblems for an entry that needs a token (auth "bearer"): "Add a token for <host> in Credentials" when the token is gone or does
//     not list the host, and never the 1a websites problem (the box does not connect to that host).
//   - the Access read view's Websites row: "<host> through CuliBox" for each ticked bearer entry that loads.
//   - New session: the MCP row's lines "<name> — <host> through CuliBox" (loaded entries, never counted as left out) and the two
//     left-out words for a bearer entry (needs a token for <host>, credential store locked).
// Pure model first (node require); the page's own scripts in a vm with NO require after.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { libProblems, libBearerHosts, libEntryHost, libPhoneProblemText, LIB_ADD_TOKEN_FOR, LIB_ADD_TOKEN_LEAD, LIB_ADD_NAMED_TOKEN_FOR, LIB_ADD_NAMED_TOKEN_LEAD, LIB_CREDENTIALS_LINK } = require("../static/librarymodel.js");
const { mcpLineText, mcpLeftOutLines, accLoadedLine } = require("../static/accessmodel.js");
const { reachRows, reachSummary, reachLeftOut } = require("../static/spawnpreview.js");
const { pfvReadView } = require("../static/profileview.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const plain = (v) => JSON.parse(JSON.stringify(v)); // a vm realm's arrays are not this realm's for deepStrictEqual

const HOST = "mcp.tracker.example.com";
const DOCS = "docs.example.com";
const bearer = (name, host, token) => ({ name, kind: "mcp", origin: "added", auth: "bearer", token, source: { type: "url", url: "https://" + host + "/mcp", host }, version: {}, scripts: 0, extra: [], on_in: [] });
const TRACKER = bearer("tracker", HOST, "tracker");
const DOCSEARCH = bearer("docs-search", DOCS, "docs-key");
const PLAINURL = { name: "docs-kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com" }, version: {}, scripts: 0, extra: [], on_in: [] };
const TOK = (name, host, over) => Object.assign({ name, hosts: [{ host, port: 443 }] }, over || {});
const METAT = [TOK("grafana", "grafana.example.com", { provider: "grafana", label: "Grafana" }), TOK("tracker", HOST)];
const DRAFT = { tokens: ["grafana"], egress_allow: [], binding_hosts: ["grafana.example.com"], token: "" };

// ---- libProblems: the bearer branch ----------------------------------------------------------------------------------------

test("a bearer entry whose token is there and lists its host has no problem", () => {
  assert.deepStrictEqual(libProblems(TRACKER, DRAFT, METAT), []);
  assert.deepStrictEqual(libProblems(TRACKER, DRAFT, [TOK("tracker", HOST.toUpperCase())]), [], "host names compare case-folded, as the server does");
});

test("a bearer entry whose token entry is gone names that token; one that does not list the host says to add a token for it", () => {
  const gone = [{ code: "credential", host: DOCS, token: "docs-key", text: "Add the token docs-key for " + DOCS + " in Credentials", action: "Credentials" }];
  const unlisted = [{ code: "credential", host: DOCS, text: "Add a token for " + DOCS + " in Credentials", action: "Credentials" }];
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, METAT)), gone, "no token entry of that name");
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, [])), gone, "no tokens at all");
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, undefined)), gone);
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, METAT.concat([TOK("docs-key", "other.example.com")]))), unlisted, "the token exists and lists another host: today's line");
  // Only 443 and not private: the server sends a token nowhere else (TokenEgress{Host, Port 0 or 443, Private false}).
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", DOCS, { hosts: [{ host: DOCS, port: 8443 }] })])), unlisted);
  assert.deepStrictEqual(plain(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", DOCS, { hosts: [{ host: DOCS, port: 443, private: true }] })])), unlisted);
  assert.strictEqual(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", DOCS, { hosts: [{ host: DOCS, port: 0 }] })]).length, 0, "port 0 is 443");
  assert.strictEqual(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", DOCS, { hosts: [] })])[0].text, unlisted[0].text, "a token with no hosts exists: today's line");
});

test("a token renamed is the same as a token gone: the entry names the old name", () => {
  const renamed = [TOK("docs-key-2", DOCS)];
  const p = libProblems(DOCSEARCH, DRAFT, renamed)[0];
  assert.strictEqual(p.text, "Add the token docs-key for " + DOCS + " in Credentials");
  assert.strictEqual(p.token, "docs-key");
  // Back under its old name it loads.
  assert.deepStrictEqual(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", DOCS)]), []);
});

test("an entry that names no token at all keeps today's line: there is no name to show", () => {
  const p = libProblems(bearer("x", DOCS, ""), DRAFT, METAT)[0];
  assert.strictEqual(p.text, "Add a token for " + DOCS + " in Credentials");
  assert.strictEqual(p.token, undefined);
});

test("the final text is one constant pair: the lead, then the Credentials link word", () => {
  assert.strictEqual(LIB_ADD_TOKEN_FOR(DOCS), LIB_ADD_TOKEN_LEAD(DOCS) + LIB_CREDENTIALS_LINK);
  assert.strictEqual(libProblems(DOCSEARCH, DRAFT, [])[0].text, LIB_ADD_NAMED_TOKEN_FOR("docs-key", DOCS));
  assert.strictEqual(LIB_ADD_NAMED_TOKEN_FOR("docs-key", DOCS), LIB_ADD_NAMED_TOKEN_LEAD("docs-key", DOCS) + LIB_CREDENTIALS_LINK);
  assert.strictEqual(LIB_ADD_NAMED_TOKEN_LEAD("docs-key", DOCS), "Add the token docs-key for " + DOCS + " in ");
  assert.strictEqual(libProblems(DOCSEARCH, DRAFT, [])[0].action, LIB_CREDENTIALS_LINK);
  assert.strictEqual(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", "other.example.com")])[0].text, LIB_ADD_TOKEN_FOR(DOCS));
});

test("a bound project whose websites lack the host gets no websites problem for a bearer entry, and still does for a plain url entry", () => {
  const bound = Object.assign({}, DRAFT, { egress_allow: ["api.example.com"] });
  assert.deepStrictEqual(libProblems(TRACKER, bound, METAT), []);
  assert.deepStrictEqual(libProblems(TRACKER, DRAFT, METAT), []);
  assert.strictEqual(libProblems(PLAINURL, bound, METAT)[0].code, "not_allowed", "1a: a url entry with no token is reached from the box");
});

test("the phone shows the problem's text alone, the full sentence", () => {
  assert.strictEqual(libPhoneProblemText(libProblems(DOCSEARCH, DRAFT, [])[0]), "Add the token docs-key for " + DOCS + " in Credentials", "the token is gone");
  assert.strictEqual(libPhoneProblemText(libProblems(DOCSEARCH, DRAFT, [TOK("docs-key", "other.example.com")])[0]), "Add a token for " + DOCS + " in Credentials", "the token does not list the host");
});

// ---- mcpLineText: the two left-out words a bearer entry can have ------------------------------------------------------------

test("mcpLineText: a credential drop with a host and no provider names the host; store_locked has its own words", () => {
  assert.strictEqual(mcpLineText({ name: "tracker", host: HOST, code: "credential", provider: "" }, false), "tracker — needs a token for " + HOST);
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "credential", provider: "Sentry" }, false), "sentry — needs a Sentry token", "1a: a provider entry is unchanged");
  assert.strictEqual(mcpLineText({ name: "x", host: "", code: "credential", provider: "" }, false), "x — needs a token", "no host, no provider: unchanged");
  assert.strictEqual(mcpLineText({ name: "tracker", host: "", code: "store_locked", provider: "" }, false), "tracker — credential store locked");
});

test("mcpLeftOutLines draws a bearer entry's two drops with those words and never an Allow", () => {
  const m = mcpLeftOutLines([
    { name: "docs-search", kind: "mcp", code: "credential", host: DOCS, port: 443 },
    { name: "tracker", kind: "mcp", code: "store_locked" },
  ], { name: "infra-prod", editable: true, tokens: ["grafana"] }, "infra-prod");
  assert.deepStrictEqual(m.lines.map((l) => l.text), ["docs-search — needs a token for " + DOCS, "tracker — credential store locked"]);
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [false, false]);
});

// ---- the Access read view: the Websites row -------------------------------------------------------------------------------

const IN_VIEW = { name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/u/infra", tokens: ["grafana"], binding_hosts: ["grafana.example.com"], network: "allowlist" };
const IN_DOC = (picks) => ({ name: "infra-prod", bin: "claude", runtime: "box", default_cwd: "/home/u/infra", tokens: ["grafana"], library: picks, rev: "r1" });
const META = { aws_connections: [], static_tokens: [Object.assign(TOK("grafana", "grafana.example.com"), { env: ["G"] }), Object.assign(TOK("tracker", HOST), { env: ["T"] })] };
const ENTRIES = [TRACKER, DOCSEARCH, PLAINURL, { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" }, provider: "grafana", provider_label: "Grafana", version: {}, scripts: 0, extra: [], on_in: [] }];
const LIBTOK = METAT.map((t) => ({ name: t.name, provider: t.provider, label: t.label, hosts: t.hosts }));
const readIn = (picks, over) => Object.assign({
  view: IN_VIEW, doc: IN_DOC(picks), meta: META, creds: { store: { initialized: true, locked: false, platform: "linux" }, aws: [] },
  boxRuntime: "runc", bundleImports: true, defs: [], library: { entries: ENTRIES, tokens: LIBTOK },
}, over || {});
const websites = (rv) => rv.blocks.find((b) => b.id === "access").rows.find((r) => r.kind === "Websites");
const mcp = (name, token) => Object.assign({ kind: "mcp", name }, token ? { token } : {});

test("B3: a ticked bearer entry adds '<host> through CuliBox' to the Websites row; the row's own line is unchanged", () => {
  const rv = pfvReadView(readIn([mcp("grafana"), mcp("tracker")]));
  const row = websites(rv);
  assert.strictEqual(row.line, "the built-in list", "pfvWebsitesLine is as it was");
  assert.deepStrictEqual(row.items.map((i) => i.text), [HOST + " through CuliBox"], "the host, no entry name");
  assert.ok(row.items.every((i) => !i.missing && !i.scope && !i.tag));
});

test("B3: nothing for an unticked bearer entry, a plain url entry, or a project with no Library", () => {
  assert.deepStrictEqual(websites(pfvReadView(readIn([mcp("grafana")]))).items, []);
  assert.deepStrictEqual(websites(pfvReadView(readIn([mcp("grafana"), mcp("docs-kb")]))).items, [], "a url entry with no token is reached from the box: no 'through CuliBox'");
  assert.deepStrictEqual(websites(pfvReadView(readIn([mcp("tracker")], { library: undefined }))).items, []);
});

test("B3: two bearer entries on one host are one item; a bearer entry that cannot load (no token) is not drawn as reached", () => {
  const two = bearer("tracker-b", HOST, "tracker");
  const rv = pfvReadView(readIn([mcp("tracker"), mcp("tracker-b")], { library: { entries: ENTRIES.concat([two]), tokens: LIBTOK } }));
  assert.deepStrictEqual(websites(rv).items.map((i) => i.text), [HOST + " through CuliBox"]);
  assert.deepStrictEqual(websites(pfvReadView(readIn([mcp("docs-search")]))).items, [], "docs-key is not a token: the box reaches nothing");
});

test("B3: the Library block still counts a bearer entry with no token as needing attention", () => {
  const lib = pfvReadView(readIn([mcp("docs-search")])).blocks.find((b) => b.id === "library");
  assert.strictEqual(lib.rows[0].attn, "1 needs attention");
});

// ---- New session: the MCP row ------------------------------------------------------------------------------------------------

const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", tokens: ["grafana"], network: "allowlist", editable: true };
const RMETA = { static_tokens: [TOK("grafana", "grafana.example.com")] };
const LOADED = { mcp: [{ name: "grafana", entry: "grafana" }, { name: "tracker", entry: "tracker" }], skills: ["terraform-review", "incident-notes", "k8s-triage"], left_out: [], remote: [{ name: "tracker", host: HOST }] };
const input = (over) => Object.assign({ tier: "box", profile: PROFILE, meta: RMETA, cwd: "~/infra", mcpRows: null, library: LOADED }, over || {});
const row = (rows, id) => rows.find((r) => r.id === id);
const text = (parts) => parts.map((p) => p.t).join(" · ");

test("B4: a loaded bearer entry is one line in the MCP row, after Library; Websites and the summary are as they were", () => {
  const rows = reachRows(input());
  const ids = rows.map((r) => r.id);
  assert.strictEqual(ids[ids.indexOf("library") + 1], "mcp");
  const mcpRow = row(rows, "mcp");
  assert.strictEqual(mcpRow.k, "MCP");
  assert.deepStrictEqual(mcpRow.mcp.lines.map((l) => l.text), ["tracker — " + HOST + " through CuliBox"]);
  assert.deepStrictEqual(mcpRow.mcp.lines.map((l) => [l.host, l.loaded, l.allow]), [[HOST, true, false]], "a loaded line, flagged by reachVia alone; the host is set apart (accMCPLines' mono span); no Allow");
  assert.strictEqual(mcpRow.project, "infra-prod");
  assert.strictEqual(row(rows, "websites").v, "built-in list + grafana.example.com", "the box does not reach that host: Websites does not change");
  const sum = text(reachSummary(input()));
  assert.strictEqual(sum, "token grafana · websites: built-in list + 1 · library: 2 MCP servers, 3 skills");
  assert.ok(!sum.includes("left out"), "a loaded entry is not a left-out one");
});

test("B4: a loaded line comes before the left-out lines and is not counted with them", () => {
  const library = Object.assign({}, LOADED, { mcp: [{ name: "grafana", entry: "grafana" }, { name: "tracker", entry: "tracker" }], left_out: [{ name: "docs-search", kind: "mcp", code: "credential", host: DOCS, port: 443 }] });
  const x = input({ library });
  x.mcpRows = reachLeftOut(null, library);
  const lines = row(reachRows(x), "mcp").mcp.lines.map((l) => l.text);
  assert.deepStrictEqual(lines, ["tracker — " + HOST + " through CuliBox", "docs-search — needs a token for " + DOCS]);
  assert.ok(text(reachSummary(x)).endsWith("library: 2 MCP servers, 3 skills · 1 MCP server left out"), "one left-out server, not two");
});

test("B4: the left-out entries alone still make the row as before; no remote means no new line; Host gets none", () => {
  const library = { mcp: [], skills: [], left_out: [{ name: "docs-search", kind: "mcp", code: "credential", host: DOCS, port: 443 }] };
  const x = input({ library });
  x.mcpRows = reachLeftOut(null, library);
  assert.deepStrictEqual(row(reachRows(x), "mcp").mcp.lines.map((l) => l.text), ["docs-search — needs a token for " + DOCS]);
  assert.strictEqual(row(reachRows(input({ library: Object.assign({}, LOADED, { remote: undefined }) })), "mcp"), undefined);
  assert.strictEqual(row(reachRows(input({ library: Object.assign({}, LOADED, { remote: [] }) })), "mcp"), undefined);
  assert.strictEqual(row(reachRows(input({ tier: "host" })), "mcp"), undefined);
});

test("B4: bad remote items are dropped (no name, no host, not an object)", () => {
  const library = Object.assign({}, LOADED, { remote: [null, "x", { name: "", host: HOST }, { name: "a" }, { name: "tracker", host: HOST }] });
  assert.deepStrictEqual(row(reachRows(input({ library })), "mcp").mcp.lines.map((l) => l.name), ["tracker"]);
});

test("PB1: the phone's rows are the same rows, a line of text", () => {
  const rows = reachRows(input({ desktop: false }));
  assert.strictEqual(row(rows, "mcp").v, "tracker — " + HOST + " through CuliBox");
});

test("B5: a left-out bearer entry with the store locked reads 'credential store locked' and counts as left out", () => {
  const library = { mcp: [{ name: "grafana", entry: "grafana" }], skills: ["a"], left_out: [{ name: "tracker", kind: "mcp", code: "store_locked" }] };
  const x = input({ library });
  x.mcpRows = reachLeftOut(null, library);
  assert.strictEqual(row(reachRows(x), "mcp").v, "tracker — credential store locked");
  assert.ok(text(reachSummary(x)).endsWith("1 MCP server left out"));
});

// ---- the page: spawnLibFetch keeps `remote`; accMCPLines sets the host apart --------------------------------------------------

function fnSrc(file, name) {
  const src = read(file);
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(src);
  assert.ok(m, name + " is a top-level function of " + file);
  return src.slice(m.index, src.indexOf("\n}\n", m.index) + 2);
}
const tick = () => new Promise((r) => setImmediate(r));

test("spawnLibFetch keeps the preview's remote list, so the line is drawn", async () => {
  const painted = [];
  const ctx = vm.createContext({
    console, Object, Array, String, Number, Promise, Error, encodeURIComponent,
    api: async () => plain(LOADED), deadlineSignal: () => undefined, renderSpawnReach: () => painted.push(ctx.spawnLib.rows),
    setTimeout: () => 0, clearTimeout: () => {}, PENDING_DELAY_MS: 300,
  });
  vm.runInContext(read("spawnpanel.js").match(/^const spawnLib = .*$/m)[0] + "\n" + fnSrc("spawnpanel.js", "spawnLibFetch") + "\nthis.spawnLib = spawnLib; this.spawnLibFetch = spawnLibFetch;", ctx);
  assert.strictEqual(ctx.spawnLibFetch({ name: "infra-prod" }, ""), null);
  await tick();
  assert.deepStrictEqual(plain(painted[0].remote), [{ name: "tracker", host: HOST }]);
  assert.deepStrictEqual(plain(painted[0].mcp), [{ name: "grafana", entry: "grafana" }, { name: "tracker", entry: "tracker" }], "the preview's mcp is kept as it came: objects");
  // An older server sends none: an empty list, never undefined.
  const old = vm.createContext({ console, Object, Array, String, Number, Promise, Error, encodeURIComponent, api: async () => ({ mcp: [{ name: "a", entry: "a" }], skills: [], left_out: [] }), deadlineSignal: () => undefined, renderSpawnReach: () => {}, setTimeout: () => 0, clearTimeout: () => {}, PENDING_DELAY_MS: 300 });
  vm.runInContext(read("spawnpanel.js").match(/^const spawnLib = .*$/m)[0] + "\n" + fnSrc("spawnpanel.js", "spawnLibFetch") + "\nthis.spawnLib = spawnLib; this.spawnLibFetch = spawnLibFetch;", old);
  old.spawnLibFetch({ name: "p" }, "");
  await tick();
  assert.deepStrictEqual(plain(old.spawnLib.rows.remote), []);
});

test("accMCPLines draws a 'through CuliBox' line with the host in its mono span, as the other MCP lines do", () => {
  const doc = {};
  const mk = (t) => new Node(t, doc);
  const ctx = vm.createContext({
    console, Object, Array, String,
    document: { createTextNode: (t) => new Text(t) },
    accEl: (tag, cls, text) => { const n = mk(tag); n.className = cls || ""; if (text !== undefined) n.textContent = text; return n; },
    accKey: (n) => n,
  });
  vm.runInContext(fnSrc("accesstab.js", "accMCPLines"), ctx);
  const m = { lines: [accLoadedLine("tracker", HOST)], note: "" };
  const box = ctx.accMCPLines(m, "infra-prod", { asked: null, set() {} });
  const line = box.children[0];
  assert.strictEqual(line.textContent, "tracker — " + HOST + " through CuliBox");
  const hosts = line.children.filter((c) => c instanceof Node && c.className.split(/\s+/).includes("mcp-host"));
  assert.deepStrictEqual(hosts.map((h) => h.textContent), [HOST]);
  assert.strictEqual(line.querySelectorAll("button").length, 0, "no Allow");
});

// ---- the host as the server reads it (hostmatch.Normalize): lower case, one trailing dot dropped -------------------------------

test("libEntryHost: the entry's host as the server normalises it, from source.host or from the address", () => {
  assert.strictEqual(libEntryHost(bearer("a", "KB.Example.COM.", "t")), "kb.example.com");
  assert.strictEqual(libEntryHost({ source: { type: "url", url: "https://KB.example.com./mcp" } }), "kb.example.com", "from the address when source.host is absent");
  assert.strictEqual(libEntryHost(bearer("a", "kb.example.com", "t")), "kb.example.com");
  assert.strictEqual(libEntryHost(bearer("a", "kb.example.com..", "t")), "kb.example.com.", "one dot only, as the server does");
  assert.strictEqual(libEntryHost({ source: { type: "url", url: "not an address" } }), "");
  assert.strictEqual(libEntryHost(null), "");
});

test("a trailing dot or capitals in the stored address do not make the token look wrong, and the item shows the normalised host", () => {
  for (const host of ["kb.example.com.", "KB.Example.com", "KB.EXAMPLE.COM."]) {
    const e = bearer("kb", host, "kb-key");
    const meta = [TOK("kb-key", "kb.example.com")];
    assert.deepStrictEqual(libProblems(e, DRAFT, meta), [], host);
    assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "kb" }], [e], meta), ["kb.example.com"], host);
    const bad = libProblems(e, DRAFT, []);
    assert.strictEqual(bad[0].host, "kb.example.com", "the words show the normalised host: " + host);
    assert.strictEqual(bad[0].text, "Add the token kb-key for kb.example.com in Credentials");
  }
  // The token side is read the same way.
  assert.deepStrictEqual(libProblems(bearer("kb", "kb.example.com", "k"), DRAFT, [TOK("k", "KB.Example.com.")]), []);
  // Two spellings of one host are one item.
  assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "a" }, { kind: "mcp", name: "b" }], [bearer("a", "kb.example.com.", "k"), bearer("b", "KB.example.com", "k")], [TOK("k", "kb.example.com")]), ["kb.example.com"]);
});

test("an entry with no host at all never says 'Add a token for  in Credentials': no problem text, no item", () => {
  const nohost = { name: "x", kind: "mcp", origin: "added", auth: "bearer", token: "k", source: { type: "url", url: "nonsense" }, version: {}, scripts: 0, extra: [], on_in: [] };
  assert.deepStrictEqual(libProblems(nohost, DRAFT, [TOK("k", "kb.example.com")]), []);
  assert.deepStrictEqual(libProblems(nohost, DRAFT, []), []);
  assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "x" }], [nohost], [TOK("k", "kb.example.com")]), []);
});

// ---- a left_out item the server sends is never drawn as loaded ----------------------------------------------------------------

test("a left_out item with code 'via' is an ordinary left-out line: not flagged loaded, no mono host, counted as left out", () => {
  const m = mcpLeftOutLines([{ name: "tracker", kind: "mcp", code: "via", host: HOST, port: 443 }], null, "");
  assert.strictEqual(m.lines[0].text, "tracker — not available in this box");
  assert.notStrictEqual(m.lines[0].loaded, true);
  const library = { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [{ name: "tracker", kind: "mcp", code: "via", host: HOST, port: 443 }] };
  const x = input({ library });
  x.mcpRows = reachLeftOut(null, library);
  assert.ok(text(reachSummary(x)).endsWith("1 MCP server left out"));
  assert.deepStrictEqual(row(reachRows(x), "mcp").mcp.lines.map((l) => l.loaded === true), [false]);
  const ctx = vm.createContext({ console, Object, Array, String, document: { createTextNode: (t) => new Text(t) },
    accEl: (tag, cls, t) => { const n = new Node(tag, {}); n.className = cls || ""; if (t !== undefined) n.textContent = t; return n; }, accKey: (n) => n });
  vm.runInContext(fnSrc("accesstab.js", "accMCPLines"), ctx);
  const line = ctx.accMCPLines(m, "p", { asked: null, set() {} }).children[0];
  assert.strictEqual(line.children.filter((c) => c instanceof Node && c.className.includes("mcp-host")).length, 0);
});
