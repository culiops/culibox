"use strict";
// librarymodel.js: the Library page's pure model (rows, counts, problems) and the three left-out line codes in accessmodel.js.
// The fixture is the mock's (docs/handover/box/2026-12-10-library-mockups/inject.js:20-31): the D1 cell texts must equal it.
const test = require("node:test");
const assert = require("node:assert");
const {
  libRowsFor, LIB_APP_TURN_ON, libScriptChip, libCount, libReachValue, libProblems, libAttention, libPhoneProblemText,
  LIB_TOKEN_LABEL, LIB_TOKEN_ONE, LIB_TOKEN_CHOICE_PROBLEM, LIB_TOKEN_STALE_LINE, LIB_LAST_TOKEN_REASON, LIB_CHOOSE_TOKENS, libSendsBearerTo, libTokenCands, libTokenGroup, libTokenNext, libBearerHosts,
  LIB_TOKEN_CHOOSE_ONE, LIB_BEARER_TOKEN_CHOICE, LIB_MAX_TOKENS, LIB_TOKEN_CAP_REASON, libTokenOff,
} = require("../static/librarymodel.js");
const { mcpLineText, mcpLeftOutLines, accessModel } = require("../static/accessmodel.js");
const { dropsRow } = require("../static/steerrail.js");

// What GET /api/library returns for the mock's rows.
const shipped = (name, description, label, extra) => Object.assign({
  name, kind: "mcp", origin: "shipped", description, source: { type: "image" }, version: { label }, scripts: 0, extra: [], on_in: [],
}, extra);
const ENTRIES = [
  shipped("grafana", "Dashboards, metrics and logs from your Grafana", "2.3.0", { provider: "grafana", provider_label: "Grafana", on_in: ["infra-prod", "culipulse"] }),
  shipped("sentry", "Errors and issues from Sentry", "0.49.0", { provider: "sentry", provider_label: "Sentry", on_in: ["culipulse"] }),
  shipped("atlassian", "Jira issues and Confluence pages", "0.23.1", { provider: "atlassian", provider_label: "Atlassian" }),
  shipped("playwright", "A browser the agent can drive", "0.0.83", { every_box: true }),
  { name: "docs-kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com" }, version: {}, scripts: 0, extra: [], on_in: ["infra-prod"] },
  { name: "pre-flight", kind: "skill", origin: "shipped", description: "Assess the risk of a production change before applying it", source: { type: "image" }, version: { commit: "3f9c2ab1d0e5" }, scripts: 0, extra: [], on_in: ["infra-prod"] },
  { name: "terraform-review", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/terraform-review" }, version: { commit: "a1b2c3d4e5f6" }, scripts: 0, extra: [], on_in: ["infra-prod"] },
  { name: "incident-notes", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/incident-notes" }, version: { commit: "a1b2c3d4e5f6" }, scripts: 1, extra: [], on_in: [] },
];

const ROW = (o) => Object.assign({ chip: "", subMono: false, versionMono: false, versionMuted: false, onMuted: false, actions: [] }, o);

test("libRowsFor: the MCP table equals the mock's D1 cells", () => {
  assert.deepStrictEqual(libRowsFor(ENTRIES, "mcp"), [
    ROW({ name: "grafana", sub: "Dashboards, metrics and logs from your Grafana", from: "CuliBox", version: "2.3.0", on: "infra-prod, culipulse" }),
    ROW({ name: "sentry", sub: "Errors and issues from Sentry", from: "CuliBox", version: "0.49.0", on: "culipulse" }),
    ROW({ name: "atlassian", sub: "Jira issues and Confluence pages", from: "CuliBox", version: "0.23.1", on: "no project", onMuted: true }),
    ROW({ name: "playwright", sub: "A browser the agent can drive", from: "CuliBox", version: "0.0.83", on: "every box" }),
    ROW({ name: "docs-kb", sub: "mcp.example-kb.com", subMono: true, from: "Added by you", version: "live service", versionMuted: true, on: "infra-prod", actions: ["remove"] }),
  ]);
});

test("libRowsFor: the skills table equals the mock's D1 cells", () => {
  assert.deepStrictEqual(libRowsFor(ENTRIES, "skill"), [
    ROW({ name: "pre-flight", sub: "Assess the risk of a production change before applying it", from: "CuliBox", version: "3f9c2ab", versionMono: true, on: "infra-prod" }),
    ROW({ name: "terraform-review", sub: "github.com/example-org/agent-skills", subMono: true, from: "Added by you", version: "a1b2c3d", versionMono: true, on: "infra-prod", actions: ["view", "remove"] }),
    ROW({ name: "incident-notes", sub: "github.com/example-org/agent-skills", subMono: true, chip: "runs 1 script", from: "Added by you", version: "a1b2c3d", versionMono: true, on: "no project", onMuted: true, actions: ["view", "remove"] }),
  ]);
});

test("libRowsFor: odd input draws nothing wrong", () => {
  assert.deepStrictEqual(libRowsFor(undefined, "mcp"), []);
  assert.deepStrictEqual(libRowsFor(null, "skill"), []);
  assert.deepStrictEqual(libRowsFor([null, 3, { kind: "mcp" }], "mcp"), [], "an entry with no name is not a row");
  assert.deepStrictEqual(libRowsFor(ENTRIES, "plugin"), []);
  // a description wins over the repository; no description and no source says nothing
  const bare = libRowsFor([{ name: "x", kind: "skill", origin: "added", version: {}, on_in: [] }], "skill")[0];
  assert.strictEqual(bare.sub, "");
  assert.strictEqual(bare.version, "");
  // a url with no host field falls back to the url's own host
  const u = libRowsFor([{ name: "kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com/mcp" }, version: {}, on_in: [] }], "mcp")[0];
  assert.strictEqual(u.sub, "mcp.example-kb.com");
  assert.strictEqual(u.subMono, true);
  // every_box wins over on_in; two scripts say so
  const eb = libRowsFor([{ name: "p", kind: "mcp", origin: "shipped", every_box: true, on_in: ["a"], version: { label: "1" }, scripts: 0 }], "mcp")[0];
  assert.strictEqual(eb.on, "every box");
  assert.strictEqual(libRowsFor([{ name: "s", kind: "skill", origin: "added", scripts: 2, version: {}, on_in: [] }], "skill")[0].chip, "runs 2 scripts");
});

test("libScriptChip", () => {
  assert.strictEqual(libScriptChip(1), "runs 1 script");
  assert.strictEqual(libScriptChip(2), "runs 2 scripts");
  assert.strictEqual(libScriptChip(12), "runs 12 scripts");
  assert.strictEqual(libScriptChip(0), "");
  assert.strictEqual(libScriptChip(undefined), "");
  assert.strictEqual(libScriptChip(-1), "");
});

test("libCount: a zero kind is omitted; both zero is empty", () => {
  const T = [[1, 0, "library: 1 MCP server"], [0, 2, "library: 2 skills"], [1, 2, "library: 1 MCP server, 2 skills"], [2, 1, "library: 2 MCP servers, 1 skill"], [0, 0, ""]];
  for (const [m, s, want] of T) assert.strictEqual(libCount(m, s), want, m + "/" + s);
  // the preview's name lists work as well as counts
  assert.strictEqual(libCount(["grafana"], ["a", "b"]), "library: 1 MCP server, 2 skills");
  assert.strictEqual(libCount(undefined, undefined), "");
});

test("libReachValue: the New session row's words", () => {
  assert.strictEqual(libReachValue(["grafana"], ["pre-flight", "terraform-review"]), "MCP grafana · Skills pre-flight, terraform-review");
  assert.strictEqual(libReachValue(["grafana", "sentry"], []), "MCP grafana, sentry");
  assert.strictEqual(libReachValue([], ["pre-flight"]), "Skills pre-flight");
  assert.strictEqual(libReachValue([], []), "");
  assert.strictEqual(libReachValue(undefined, undefined), "");
});

test("libAttention", () => {
  assert.strictEqual(libAttention(1), "1 needs attention");
  assert.strictEqual(libAttention(2), "2 need attention");
  assert.strictEqual(libAttention(0), "");
});

// ---- libProblems
const SENTRY = ENTRIES[1];
const GRAFANA = ENTRIES[0];
const DOCS = ENTRIES[4];
const TMETA = [
  { name: "sentry-prod", provider: "sentry", label: "Sentry" },
  { name: "sentry-dev", provider: "sentry", label: "Sentry" },
  { name: "grafana", provider: "grafana", label: "Grafana" },
];
const proj = (over) => Object.assign({ name: "infra-prod", tokens: [], egress_allow: [], binding_hosts: [], aws_connections: ["sandbox"] }, over);

test("libProblems: a provider entry needs a bound token of that provider", () => {
  assert.deepStrictEqual(libProblems(SENTRY, proj({ tokens: [] }), TMETA), [{ code: "credential", text: "Needs a Sentry token in this project.", action: "Add access" }]);
  assert.deepStrictEqual(libProblems(SENTRY, proj({ tokens: ["grafana"] }), TMETA), [{ code: "credential", text: "Needs a Sentry token in this project.", action: "Add access" }], "a token of another provider does not count");
  assert.deepStrictEqual(libProblems(SENTRY, proj({ tokens: ["sentry-prod"] }), TMETA), []);
  assert.deepStrictEqual(libProblems(GRAFANA, proj({ tokens: ["grafana"] }), TMETA), []);
});

test("no choice, 2 bound: the choose line", () => {
  const two = proj({ tokens: ["sentry-prod", "sentry-dev"] });
  assert.deepStrictEqual(libProblems(SENTRY, two, TMETA), [{ code: "token_choice", text: "This project has more than one Sentry token. Choose which ones it uses." }]);
  assert.deepStrictEqual(libProblems(SENTRY, Object.assign({}, two, { tokens_chosen: ["sentry-dev"] }), TMETA), []);
  assert.deepStrictEqual(libProblems(SENTRY, Object.assign({}, two, { tokens_chosen: ["sentry-dev", "sentry-prod"] }), TMETA), [], "two chosen, both bound");
  assert.deepStrictEqual(libProblems(SENTRY, Object.assign({}, proj({ tokens: [] }), { tokens_chosen: ["sentry-dev"] }), TMETA).map((p) => p.code), ["credential", "token_stale"], "none bound: Add access, and the saved one is told");
  assert.deepStrictEqual(libProblems(SENTRY, Object.assign({}, proj({ tokens: ["sentry-prod"] }), { tokens_chosen: ["sentry-prod"] }), TMETA), []);
  assert.deepStrictEqual(libProblems(SENTRY, Object.assign({}, two, { tokens_chosen: [] }), TMETA).map((p) => p.code), ["token_choice"], "an empty choice is no choice");
  assert.strictEqual(LIB_TOKEN_LABEL, "Tokens");
  assert.strictEqual(LIB_TOKEN_ONE, "Token", "the add dialog picks one");
  assert.strictEqual(LIB_TOKEN_CHOICE_PROBLEM("Sentry"), "This project has more than one Sentry token. Choose which ones it uses.");
  assert.strictEqual(LIB_LAST_TOKEN_REASON, "Turn the entry off to stop using it");
});

test("libProblems: no meta knows no provider; a bad entry says nothing", () => {
  assert.deepStrictEqual(libProblems(SENTRY, proj({ tokens: ["sentry-prod"] }), undefined).map((p) => p.code), ["credential"]);
  assert.deepStrictEqual(libProblems(null, proj(), TMETA), []);
  assert.deepStrictEqual(libProblems(ENTRIES[5], proj(), TMETA), [], "a skill has no problem line");
  assert.deepStrictEqual(libProblems(ENTRIES[3], proj(), TMETA), [], "playwright needs nothing");
});

test("libProblems: a remote host the project does not list", () => {
  const want = [{ code: "not_allowed", host: "mcp.example-kb.com", text: "mcp.example-kb.com is not in this project's websites, so a box cannot reach it.", action: "Add to Websites" }];
  assert.deepStrictEqual(libProblems(DOCS, proj(), TMETA), want);
  assert.deepStrictEqual(libProblems(DOCS, proj({ egress_allow: ["mcp.example-kb.com"] }), TMETA), [], "listed");
  assert.deepStrictEqual(libProblems(DOCS, proj({ egress_allow: ["*.example-kb.com"] }), TMETA), [], "listed by a wildcard");
  assert.deepStrictEqual(libProblems(DOCS, proj({ binding_hosts: ["mcp.example-kb.com"] }), TMETA), [], "listed through a binding");
  assert.deepStrictEqual(libProblems(DOCS, proj({ egress_allow: ["other.example.com"], binding_hosts: ["x.example.com"] }), TMETA), want);
  const unbound = { name: "bare", tokens: [], egress_allow: [], aws_connections: [], github_owners: [] };
  assert.deepStrictEqual(libProblems(DOCS, unbound, TMETA), [], "a project with no credentials has no websites to add to");
  assert.deepStrictEqual(libProblems(DOCS, proj({ aws_connections: [], tokens: ["grafana"] }), TMETA), want, "a token counts as a credential");
});

test("libProblems: a host a bound token reaches counts as listed, also in an unsaved draft", () => {
  const meta = TMETA.concat([{ name: "kb-token", provider: "other", label: "Other", hosts: [{ host: "mcp.example-kb.com", port: 443 }, { host: "x.example.com", port: 8443 }] }]);
  const tick = proj({ tokens: ["kb-token"], binding_hosts: [] });
  assert.deepStrictEqual(libProblems(DOCS, tick, meta), []);
  assert.deepStrictEqual(libProblems(DOCS, proj({ tokens: [] , aws_connections: ["sandbox"] }), meta).map((p) => p.code), ["not_allowed"], "a token that is not bound adds nothing");
  const other = Object.assign({}, DOCS, { source: { type: "url", url: "https://x.example.com/mcp", host: "x.example.com" } });
  assert.deepStrictEqual(libProblems(other, tick, meta).map((p) => p.code), ["not_allowed"], "a token host on another port is not reachable over 443");
});

test("libProblems: an address with a port names its host without the port", () => {
  const e = { name: "kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com:443/mcp" }, version: {}, on_in: [] };
  assert.strictEqual(libProblems(e, proj(), TMETA)[0].host, "mcp.example-kb.com");
  assert.strictEqual(libRowsFor([e], "mcp")[0].sub, "mcp.example-kb.com");
  assert.deepStrictEqual(libProblems(e, proj({ egress_allow: ["mcp.example-kb.com"] }), TMETA), []);
});

test("the model works in a context with no require and no module (the page)", () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const path = require("node:path");
  const ctx = vm.createContext({});
  for (const f of ["libraryfolders.js", "accessmodel.js", "librarymodel.js"]) vm.runInContext(fs.readFileSync(path.join(__dirname, "../static", f), "utf8"), ctx, { filename: f });
  assert.strictEqual(vm.runInContext(`libReachValue([], [], [], ["ops"]) + " / " + libCount(0, 0, 0, 1)`, ctx), "Folders ops / library: 1 folder");
  const out = vm.runInContext(`JSON.stringify([libRowsFor(${JSON.stringify(ENTRIES)}, "mcp").length, libProblems(${JSON.stringify(DOCS)}, ${JSON.stringify(proj())}, []).map((p) => p.code), libProblems(${JSON.stringify(DOCS)}, ${JSON.stringify(proj({ egress_allow: ["mcp.example-kb.com"] }))}, []).length, mcpLineText({name: "a", code: "image"}, false)])`, ctx);
  assert.deepStrictEqual(JSON.parse(out), [5, ["not_allowed"], 0, "a \u2014 not available in this box"]);
});

test("libPhoneProblemText", () => {
  assert.strictEqual(libPhoneProblemText({ code: "credential", text: "Needs a Sentry token in this project.", action: "Add access" }), "Needs a Sentry token in this project.");
  assert.strictEqual(libPhoneProblemText({ code: "not_allowed", host: "mcp.example-kb.com", text: "x", action: "Add to Websites" }), "mcp.example-kb.com is not in this project's websites.");
  assert.strictEqual(libPhoneProblemText({ code: "token_choice", text: "This project has more than one Sentry token. Choose which ones it uses." }), "This project has more than one Sentry token. Choose which ones it uses.");
  assert.strictEqual(libPhoneProblemText(null), "");
});

// ---- the left-out lines
test("mcpLineText: credential, token_choice and image", () => {
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "credential", provider: "Sentry" }, false), "sentry — needs a Sentry token");
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "credential" }, false), "sentry — needs a token");
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "token_choice", provider: "Sentry" }, false), "sentry — choose which Sentry tokens it uses");
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "token_choice" }, false), "sentry — choose which tokens it uses");
  assert.strictEqual(mcpLineText({ name: "docs-kb", host: "", code: "image" }, false), "docs-kb — not available in this box");
});

test("mcpLineText: a Mac VM that does not share the Library folder yet names the fix (#438)", () => {
  const want = "docs-kb — needs a box VM restart first: press Apply in Settings › VM folders";
  assert.strictEqual(mcpLineText({ name: "docs-kb", host: "", code: "vm_not_shared" }, false), want);
  assert.strictEqual(mcpLineText({ name: "docs-kb", kind: "skill", code: "vm_not_shared" }, false), want);
});

test("mcpLeftOutLines passes the provider to the line", () => {
  const m = mcpLeftOutLines([
    { kind: "mcp", name: "sentry", code: "credential", provider: "Sentry" },
    { kind: "mcp", name: "grafana", code: "token_choice", provider: "Grafana" },
    { kind: "mcp", name: "x", code: "image" },
  ], { name: "work", editable: true }, "work");
  assert.deepStrictEqual(m.lines.map((l) => l.text), [
    "sentry — needs a Sentry token",
    "grafana — choose which Grafana tokens it uses",
    "x — not available in this box",
  ]);
  assert.deepStrictEqual(m.lines.map((l) => l.allow), [false, false, false]);
  assert.strictEqual(m.lines[0].provider, "Sentry");
  assert.strictEqual(m.note, "");
});

test("all stale with two or more bound: choose again, and each stale token is told", () => {
  const three = proj({ tokens: ["sentry-prod", "sentry-dev"] });
  const gone = Object.assign({}, three, { tokens_chosen: ["sentry-old"] });
  assert.deepStrictEqual(libProblems(SENTRY, gone, TMETA), [
    { code: "token_choice", text: "This project has more than one Sentry token. Choose which ones it uses." },
    { code: "token_stale", token: "sentry-old", text: "sentry-old: no longer in this project" },
  ]);
});

test("a or an before the provider: Sentry gets a, Atlassian gets an, in the problem line and in the left-out line", () => {
  const ATL = ENTRIES[2];
  const meta = [{ name: "atl", provider: "atlassian", label: "Atlassian" }];
  assert.strictEqual(libProblems(SENTRY, proj({ tokens: [] }), TMETA)[0].text, "Needs a Sentry token in this project.");
  assert.strictEqual(libProblems(ATL, proj({ tokens: [] }), meta)[0].text, "Needs an Atlassian token in this project.");
  assert.strictEqual(libPhoneProblemText(libProblems(ATL, proj({ tokens: [] }), meta)[0]), "Needs an Atlassian token in this project.");
  assert.strictEqual(mcpLineText({ name: "atlassian", host: "", code: "credential", provider: "Atlassian" }, false), "atlassian — needs an Atlassian token");
  assert.strictEqual(mcpLineText({ name: "atlassian", host: "", code: "credential", provider: "atlassian" }, false), "atlassian — needs an atlassian token");
  assert.strictEqual(mcpLineText({ name: "sentry", host: "", code: "credential", provider: "Sentry" }, false), "sentry — needs a Sentry token");
  assert.strictEqual(mcpLeftOutLines([{ name: "atlassian", code: "credential", provider: "Atlassian" }], { name: "p" }, "p").lines[0].text, "atlassian — needs an Atlassian token");
});

// ---- Task 23 (R14): a session's bundle_drops carry the Library's drops as kind mcp / skill -------------------------------

const SENTRY_DROP = { kind: "mcp", name: "sentry", reason: "r", code: "credential", provider: "Sentry" };
const KB_DROP = { kind: "mcp", name: "docs-kb", reason: "r", host: "mcp.example-kb.com", port: 443, code: "not_allowed", allowable: true };
const SKILL_IMAGE = { kind: "skill", name: "x", code: "image", reason: "not available in this box" };
const WORK = { name: "work", editable: true, runtime: "box", aws_connections: ["staging-read"], egress_allow: [] };
const leftOutModel = (drops, over) => accessModel({
  session: Object.assign({ id: "s1", agent: "work", cwd: "/w", runtime: "box", created: "2026-12-10T10:00:00Z", bundle_drops: drops }, over),
  meta: { profile: WORK }, nowMs: Date.parse("2026-12-10T12:00:00Z"),
});

test("accessModel: a credential drop and a not_allowed drop are both MCP lines, the provider label in the first", () => {
  const m = leftOutModel([SENTRY_DROP, KB_DROP]).containment;
  assert.deepStrictEqual(m.mcp.lines.map((l) => l.text), ["sentry \u2014 needs a Sentry token", "docs-kb \u2014 mcp.example-kb.com is not allowed"]);
  assert.strictEqual(m.mcp.lines[0].provider, "Sentry");
  assert.strictEqual(m.mcp.lines[1].allow, true);
  assert.strictEqual(m.dropped, null, "nothing is left for the old text");
});

test("accessModel: a skill drop with a code is no MCP line; its words come from the left-out row, none of them undefined", () => {
  for (const [code, words] of [["image", "x \u2014 not available in this box"], ["host_skill", "x \u2014 your own Claude setup has a skill with this name"], ["not_in_library", "x \u2014 is not in the library"]]) {
    const alone = leftOutModel([{ kind: "skill", name: "x", code }]).containment;
    assert.strictEqual(alone.mcp, null, code + ": a skill alone makes no MCP lines");
    assert.strictEqual(alone.dropped.v, words);
    const mixed = leftOutModel([SENTRY_DROP, { kind: "skill", name: "x", code }]).containment;
    assert.strictEqual(mixed.mcp.lines.length, 1, code + ": counted as one MCP server, not two");
    assert.deepStrictEqual(mixed.mcp.lines.map((l) => l.name), ["sentry"]);
    assert.strictEqual(mixed.dropped.v, words, "the skill keeps its words after the lines");
  }
});

test("accessModel: a skill drop without a code keeps the reason text, as before", () => {
  const m = leftOutModel([SENTRY_DROP, { kind: "skill", name: "x", reason: "not copied" }]).containment;
  assert.strictEqual(m.dropped.v, "x \u2014 not copied");
  assert.strictEqual(leftOutModel([SKILL_IMAGE]).containment.dropped.v, "x \u2014 not available in this box");
});

test("dropsRow: a coded skill drop reads in mcpLineText's words, grouped with the rest, and never opens the Access link", () => {
  const row = dropsRow({ id: "s1", bundle_drops: [{ kind: "settings", name: "hooks", reason: "not copied" }, { kind: "skill", name: "x", code: "host_skill" }, { kind: "skill", name: "y", code: "not_in_library" }] });
  assert.strictEqual(row.v, "hooks \u2014 not copied; x \u2014 your own Claude setup has a skill with this name; y \u2014 is not in the library");
  assert.strictEqual(row.home, undefined, "a skill line has no Allow: no link to the Access tab");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "skill", name: "", code: "image" }] }), null, "no name: no line");
});

test("dropsRow: a plugin's server drop is named <plugin>/<server> on the rail, as in the Access tab (M4); a Library entry's drops are never rewritten", () => {
  const plug = { kind: "mcp", name: "plugin_acme_feed", entry: "acme", code: "not_allowed", host: "feed.example.com", port: 443, allowable: true };
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [plug] }).v, "acme/feed \u2014 feed.example.com is not allowed");
  const name = dropsRow({ id: "s1", bundle_drops: [{ kind: "mcp", name: "plugin_acme_feed_and_more_long", entry: "acme", code: "name_too_long" }] }).v;
  assert.ok(name.startsWith("acme/feed_and_more_long \u2014 "), name);
  // The coupling: a Library MCP drop is named <entry> or <entry>-<token>, which never starts "plugin_<entry>_".
  const own = [
    { kind: "mcp", name: "sentry", entry: "sentry", code: "credential" },
    { kind: "mcp", name: "sentry-prod", entry: "sentry", code: "credential" },
    { kind: "mcp", name: "plugin_acme_feed", entry: "", code: "http", host: "h.example.com" },
    { kind: "mcp", name: "plugin_acme_", entry: "acme", code: "http", host: "h.example.com" },
  ];
  const got = dropsRow({ id: "s1", bundle_drops: own }).v.split(/; (?=[a-z_-]+ \u2014 )/);
  assert.deepStrictEqual(got.map((l) => l.split(" \u2014 ")[0]), ["sentry", "sentry-prod", "plugin_acme_feed", "plugin_acme_"]);
});

test("dropsRow: a coded MCP drop names its provider, as the Access tab does (R4)", () => {
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [SENTRY_DROP] }).v, "sentry \u2014 needs a Sentry token");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "mcp", name: "sentry", code: "token_choice", provider: "Sentry" }] }).v, "sentry \u2014 choose which Sentry tokens it uses");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "mcp", name: "sentry", code: "credential" }] }).v, "sentry \u2014 needs a token", "no provider: the generic line");
});

test("dropsRow: a skill drop with no code is the old grouped text; a skill and an MCP drop sharing a reason stay apart", () => {
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [SKILL_IMAGE] }).v, "x \u2014 not available in this box");
  assert.strictEqual(dropsRow({ id: "s1", bundle_drops: [{ kind: "skill", name: "a", reason: "r" }, { kind: "skill", name: "b", reason: "r" }] }).v, "a, b \u2014 r");
});

const STALE_OLD = { code: "token_stale", token: "sentry-old", text: "sentry-old: no longer in this project" };

test("one stale of two chosen: a stale line naming it", () => {
  const d = Object.assign({}, proj({ tokens: ["sentry-prod", "sentry-dev"] }), { tokens_chosen: ["sentry-prod", "sentry-old"] });
  assert.deepStrictEqual(libProblems(SENTRY, d, TMETA), [STALE_OLD]);
  assert.strictEqual(LIB_TOKEN_STALE_LINE("sentry-old"), "sentry-old: no longer in this project");
  // The phone shows the line as it is.
  assert.strictEqual(libPhoneProblemText(libProblems(SENTRY, d, TMETA)[0]), "sentry-old: no longer in this project");
});

test("all stale with one bound: a choose line for the one token (as Go's token_choice), then the stale line, no silent pick", () => {
  const d = Object.assign({}, proj({ tokens: ["sentry-prod"] }), { tokens_chosen: ["sentry-old"] });
  assert.deepStrictEqual(libProblems(SENTRY, d, TMETA), [{ code: "token_choice", text: "Choose the Sentry token it uses." }, STALE_OLD]);
  assert.strictEqual(LIB_TOKEN_CHOOSE_ONE("Grafana"), "Choose the Grafana token it uses.");
  assert.deepStrictEqual(libProblems(SENTRY, proj({ tokens: ["sentry-prod"] }), TMETA), [], "no saved choice and one token: that token is used");
});

test("all stale with none bound: Add access, then the stale line", () => {
  const d = Object.assign({}, proj({ tokens: [] }), { tokens_chosen: ["sentry-old"] });
  assert.deepStrictEqual(libProblems(SENTRY, d, TMETA).map((p) => p.code), ["credential", "token_stale"]);
});

// ---- bearer entries: candidates are the tokens that may be sent to the host --------------------------------------------------

const BEARER = { name: "kb-bearer", kind: "mcp", origin: "added", auth: "bearer", token: "kb-a", source: { type: "url", url: "https://mcp.kb.example.com/mcp", host: "mcp.kb.example.com" }, version: {}, scripts: 0, extra: [], on_in: [] };
const BMETA = [
  { name: "kb-a", hosts: [{ host: "mcp.kb.example.com", port: 443 }] },
  { name: "kb-b", hosts: [{ host: "MCP.kb.example.com.", port: 0 }] },
  { name: "kb-8443", hosts: [{ host: "mcp.kb.example.com", port: 8443 }] },
  { name: "kb-private", hosts: [{ host: "mcp.kb.example.com", port: 443, private: true }] },
  { name: "other", hosts: [{ host: "other.example.com", port: 443 }] },
];

test("a bearer entry with two candidates and no choice: no problem (the default)", () => {
  assert.deepStrictEqual(libTokenCands(BEARER, proj(), BMETA), ["kb-a", "kb-b"]);
  assert.deepStrictEqual(libProblems(BEARER, proj(), BMETA), []);
});

test("a bearer entry with a choice: a candidate is fine, one that no longer sends to the host is stale, all stale asks to choose or adds the credential line", () => {
  assert.deepStrictEqual(libProblems(BEARER, proj({ tokens_chosen: ["kb-b"] }), BMETA), [], "chosen, and not bound: a bearer token never enters the box");
  assert.deepStrictEqual(libProblems(BEARER, proj({ tokens_chosen: ["kb-a", "kb-8443"] }), BMETA), [{ code: "token_stale", token: "kb-8443", text: "kb-8443: no longer in this project" }]);
  assert.deepStrictEqual(libProblems(BEARER, proj({ tokens_chosen: ["kb-private"] }), BMETA), [
    { code: "token_choice", host: "mcp.kb.example.com", text: "Choose which tokens for mcp.kb.example.com it uses." },
    { code: "token_stale", token: "kb-private", text: "kb-private: no longer in this project" },
  ], "all stale, two candidates: a choose line naming the host (as Go's token_choice), then the stale line");
  assert.deepStrictEqual(libProblems(BEARER, proj({ tokens_chosen: ["kb-private"] }), BMETA.slice(1)).map((p) => p.code), ["token_choice", "token_stale"], "all stale, one candidate: the choose line too");
  assert.strictEqual(LIB_BEARER_TOKEN_CHOICE("h.example.com"), "Choose which tokens for h.example.com it uses.");
  assert.deepStrictEqual(libProblems(BEARER, proj({ tokens_chosen: ["gone"] }), BMETA.slice(2)).map((p) => p.code), ["credential", "token_stale"], "no candidate at all: Add a token for the host");
});

test("libBearerHosts: a chosen token that sends to the host loads the entry, though its own default is gone", () => {
  const entries = [BEARER];
  assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "kb-bearer" }], entries, BMETA.slice(1)), [], "default kb-a is gone: it does not load");
  assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "kb-bearer", tokens: ["kb-b"] }], entries, BMETA.slice(1)), ["mcp.kb.example.com"]);
  assert.deepStrictEqual(libBearerHosts([{ kind: "mcp", name: "kb-bearer", tokens: ["kb-8443"] }], entries, BMETA), []);
});

test("libTokenCands: stdio is the bound tokens of the provider in the meta's order; anything else has none", () => {
  assert.deepStrictEqual(libTokenCands(SENTRY, proj({ tokens: ["sentry-dev", "sentry-prod", "grafana"] }), TMETA), ["sentry-prod", "sentry-dev"]);
  assert.deepStrictEqual(libTokenCands(SENTRY, proj({ tokens: [] }), TMETA), []);
  assert.deepStrictEqual(libTokenCands(DOCS, proj({ tokens: ["sentry-prod"] }), TMETA), [], "no provider");
  assert.deepStrictEqual(libTokenCands(ENTRIES[5], proj(), TMETA), [], "a skill");
  assert.deepStrictEqual(libTokenCands(null, proj(), TMETA), []);
});

test("libSendsBearerTo agrees with the shared table", () => {
  const rows = JSON.parse(require("node:fs").readFileSync(require("node:path").join(__dirname, "..", "..", "testdata", "sends-bearer-448.json"), "utf8"));
  assert.ok(rows.length >= 10);
  for (const r of rows) assert.strictEqual(libSendsBearerTo({ name: "t", hosts: r.hosts }, r.host), r.want, r.name);
  assert.strictEqual(libSendsBearerTo(null, "api.example.com"), false);
  assert.strictEqual(libSendsBearerTo({ name: "t" }, "api.example.com"), false);
});

test("the new model names work in a context with no require and no module (the page)", () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const path = require("node:path");
  const ctx = vm.createContext({});
  for (const f of ["accessmodel.js", "librarymodel.js"]) vm.runInContext(fs.readFileSync(path.join(__dirname, "../static", f), "utf8"), ctx, { filename: f });
  const out = vm.runInContext(`JSON.stringify([libSendsBearerTo({ hosts: [{ host: "A.example.com.", port: 0 }] }, "a.example.com"), libTokenCands(${JSON.stringify(BEARER)}, {}, ${JSON.stringify(BMETA)}), libProblems(${JSON.stringify(SENTRY)}, { tokens: ["sentry-prod"], tokens_chosen: ["sentry-old"] }, ${JSON.stringify(TMETA)}).map((p) => p.text), LIB_TOKEN_LABEL, LIB_LAST_TOKEN_REASON])`, ctx);
  assert.deepStrictEqual(JSON.parse(out), [true, ["kb-a", "kb-b"], ["Choose the Sentry token it uses.", "sentry-old: no longer in this project"], "Tokens", "Turn the entry off to stop using it"]);
});

// ---- the tick group (#448): the one model the project page and the phone editor draw ----------------------------------------------

test("libTokenGroup: shown with two or more candidates or a stale saved token; rows are the candidates then the stale names", () => {
  const two = proj({ tokens: ["sentry-prod", "sentry-dev"] });
  assert.strictEqual(LIB_CHOOSE_TOKENS, "Choose tokens");
  assert.strictEqual(libTokenGroup(SENTRY, proj({ tokens: ["sentry-prod"] }), TMETA), null, "one candidate, nothing stale: nothing to choose");
  assert.strictEqual(libTokenGroup(SENTRY, proj({ tokens: [] }), TMETA), null);
  assert.strictEqual(libTokenGroup(ENTRIES[5], two, TMETA), null, "a skill");
  assert.strictEqual(libTokenGroup(null, two, TMETA), null);
  const g = libTokenGroup(SENTRY, two, TMETA);
  assert.deepStrictEqual([g.rows, g.on, g.bearer, g.stale, g.last], [["sentry-prod", "sentry-dev"], [], false, [], ""]);
  const stale = libTokenGroup(SENTRY, Object.assign({}, two, { tokens_chosen: ["sentry-dev", "sentry-old"] }), TMETA);
  assert.deepStrictEqual([stale.rows, stale.on, stale.stale.map((q) => q.token)], [["sentry-prod", "sentry-dev", "sentry-old"], ["sentry-dev", "sentry-old"], ["sentry-old"]]);
  const one = libTokenGroup(SENTRY, Object.assign({}, proj({ tokens: ["sentry-prod"] }), { tokens_chosen: ["sentry-old"] }), TMETA);
  assert.deepStrictEqual(one.rows, ["sentry-prod", "sentry-old"], "one candidate and a stale token: shown");
});

test("libTokenGroup: a bearer entry shows its own token ticked when nothing is saved, and its only tick stays", () => {
  const g = libTokenGroup(BEARER, proj(), BMETA);
  assert.deepStrictEqual([g.rows, g.on, g.bearer, g.last], [["kb-a", "kb-b"], ["kb-a"], true, "kb-a"]);
  const both = libTokenGroup(BEARER, proj({ tokens_chosen: ["kb-a", "kb-b"] }), BMETA);
  assert.deepStrictEqual([both.on, both.last], [["kb-a", "kb-b"], ""]);
  const b = libTokenGroup(BEARER, proj({ tokens_chosen: ["kb-b"] }), BMETA);
  assert.strictEqual(b.last, "kb-b");
});

test("libTokenNext: the candidates' order; none ticked saves none; a bearer list back to its default alone saves none unless one was saved before", () => {
  const two = proj({ tokens: ["sentry-prod", "sentry-dev"] });
  const g = libTokenGroup(SENTRY, two, TMETA);
  assert.deepStrictEqual(libTokenNext(SENTRY, g, "sentry-dev", true, false), ["sentry-dev"]);
  const g1 = libTokenGroup(SENTRY, Object.assign({}, two, { tokens_chosen: ["sentry-dev"] }), TMETA);
  assert.deepStrictEqual(libTokenNext(SENTRY, g1, "sentry-prod", true, false), ["sentry-prod", "sentry-dev"], "candidate order, not tick order");
  assert.strictEqual(libTokenNext(SENTRY, g1, "sentry-dev", false, true), null, "a stdio entry with nothing ticked saves no choice");
  const b = libTokenGroup(BEARER, proj({ tokens_chosen: ["kb-a", "kb-b"] }), BMETA);
  assert.strictEqual(libTokenNext(BEARER, b, "kb-b", false, false), null, "back to [default]: no choice, when none was saved");
  assert.deepStrictEqual(libTokenNext(BEARER, b, "kb-b", false, true), ["kb-a"], "a choice saved before stays");
  assert.deepStrictEqual(libTokenNext(BEARER, b, "kb-a", false, false), ["kb-b"]);
});

// Nine Sentry tokens bound: one more than a pick may name (config.MaxPickTokens).
const NINE = Array.from({ length: 9 }, (_, i) => "sentry-" + i);
const NINE_META = NINE.map((name) => ({ name, provider: "sentry", label: "Sentry" }));

test("libTokenOff: the last bearer tick, and once LIB_MAX_TOKENS are ticked every unticked box, is off with its reason", () => {
  assert.strictEqual(LIB_MAX_TOKENS, 8);
  assert.strictEqual(LIB_TOKEN_CAP_REASON, "At most 8 tokens per entry");
  const seven = libTokenGroup(SENTRY, proj({ tokens: NINE, tokens_chosen: NINE.slice(0, 7) }), NINE_META);
  assert.deepStrictEqual(NINE.map((n) => libTokenOff(seven, n)), NINE.map(() => ""), "seven ticked: every box can change");
  const eight = libTokenGroup(SENTRY, proj({ tokens: NINE, tokens_chosen: NINE.slice(0, 8) }), NINE_META);
  assert.deepStrictEqual(NINE.map((n) => libTokenOff(eight, n)), NINE.slice(0, 8).map(() => "").concat([LIB_TOKEN_CAP_REASON]), "eight ticked: only the ninth is off");
  // A stale saved name counts: the server counts every saved name.
  const stale = libTokenGroup(SENTRY, proj({ tokens: NINE, tokens_chosen: NINE.slice(0, 7).concat(["sentry-old"]) }), NINE_META);
  assert.strictEqual(libTokenOff(stale, "sentry-8"), LIB_TOKEN_CAP_REASON);
  assert.strictEqual(libTokenOff(stale, "sentry-7"), LIB_TOKEN_CAP_REASON);
  assert.strictEqual(libTokenOff(stale, "sentry-old"), "", "a ticked box can always be unticked (unless it is a bearer entry's last)");
  // The bearer last tick keeps its own reason.
  assert.strictEqual(libTokenOff(libTokenGroup(BEARER, proj(), BMETA), "kb-a"), LIB_LAST_TOKEN_REASON);
  assert.strictEqual(libTokenOff(libTokenGroup(BEARER, proj(), BMETA), "kb-b"), "");
  assert.strictEqual(libTokenOff(null, "x"), "");
});

test("libTokenNext: a ninth tick is refused, the choice stays as it was", () => {
  const eight = libTokenGroup(SENTRY, proj({ tokens: NINE, tokens_chosen: NINE.slice(0, 8) }), NINE_META);
  assert.deepStrictEqual(libTokenNext(SENTRY, eight, "sentry-8", true, true), NINE.slice(0, 8));
  assert.deepStrictEqual(libTokenNext(SENTRY, eight, "sentry-0", false, true), NINE.slice(1, 8), "unticking still works");
});

test("the tick-group names work in a context with no require and no module (the page)", () => {
  const vm = require("node:vm");
  const fs = require("node:fs");
  const path = require("node:path");
  const ctx = vm.createContext({});
  for (const f of ["accessmodel.js", "librarymodel.js"]) vm.runInContext(fs.readFileSync(path.join(__dirname, "../static", f), "utf8"), ctx, { filename: f });
  const out = vm.runInContext(`JSON.stringify([LIB_CHOOSE_TOKENS, libTokenGroup(${JSON.stringify(BEARER)}, {}, ${JSON.stringify(BMETA)}).rows, libTokenNext(${JSON.stringify(BEARER)}, libTokenGroup(${JSON.stringify(BEARER)}, { tokens_chosen: ["kb-a", "kb-b"] }, ${JSON.stringify(BMETA)}), "kb-b", false, true), mcpLeftOutLines([{ name: "s", code: "token_stale" }], null, "p").lines[0].chooseTokens])`, ctx);
  assert.deepStrictEqual(JSON.parse(out), ["Choose tokens", ["kb-a", "kb-b"], ["kb-a"], "Choose tokens"]);
});

// Task A4: an app of the catalog is a read-only row (kind "app", origin shipped, source builtin): no View, no Remove, and its action
// says where it is turned on. It is in no other table.
test("libRowsFor: an app row is read-only and says to turn it on from the project's Apps block", () => {
  assert.strictEqual(LIB_APP_TURN_ON, "Turn on from the project's Apps block");
  const app = { name: "weekly", kind: "app", origin: "shipped", description: "A weekly report", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  assert.deepStrictEqual(libRowsFor([app], "app"), [
    ROW({ name: "weekly", sub: "A weekly report", from: "CuliBox", version: "1.0.0", on: "no project", onMuted: true, actions: [], note: LIB_APP_TURN_ON }),
  ]);
  for (const kind of ["mcp", "skill", "plugin"]) assert.deepStrictEqual(libRowsFor([app], kind), [], kind + " table holds no app");
  assert.deepStrictEqual(libRowsFor(ENTRIES, "app"), [], "no app entry, no app row");
  assert.ok(libRowsFor(ENTRIES, "mcp").every((r) => !("note" in r)), "only an app row has a note");
});

// ---- #460: an entry that leaves a token kind out (shipped atlassian leaves out confluence-scoped) ------------------------

const ATL_REASON = "mcp-atlassian cannot read Confluence with a scoped token; use the CLI: agentbox-env <token> -- curl …";
const ATL_ENTRY = shipped("atlassian", "Jira issues and Confluence pages", "0.23.1", { provider: "atlassian", provider_label: "Atlassian", leave_out: [{ kind: "confluence-scoped", reason: ATL_REASON }] });
const ATL_META = [
  { name: "atl-c", provider: "atlassian", label: "Atlassian", kind: "confluence-scoped" },
  { name: "atl-j", provider: "atlassian", label: "Atlassian", kind: "jira-scoped" },
  { name: "atl", provider: "atlassian", label: "Atlassian" },
];

test("libTokenCands (#460): a token whose kind the entry leaves out is not a candidate; \"\" and an unknown kind never are left out", () => {
  const d = proj({ tokens: ["atl-c", "atl-j", "atl"] });
  assert.deepStrictEqual(libTokenCands(ATL_ENTRY, d, ATL_META), ["atl-j", "atl"]);
  assert.deepStrictEqual(libTokenCands(ATL_ENTRY, proj({ tokens: ["atl-c", "atl-j", "atl", "atl-x"] }), ATL_META.concat([{ name: "atl-x", provider: "atlassian", kind: "no-such-kind" }])), ["atl-j", "atl", "atl-x"]);
  // An entry with no leave_out keeps every bound token.
  assert.deepStrictEqual(libTokenCands(Object.assign({}, ATL_ENTRY, { leave_out: undefined }), d, ATL_META), ["atl-c", "atl-j", "atl"]);
  assert.deepStrictEqual(libTokenCands(Object.assign({}, ATL_ENTRY, { leave_out: [] }), d, ATL_META), ["atl-c", "atl-j", "atl"]);
  // A malformed leave_out leaves nothing out.
  assert.deepStrictEqual(libTokenCands(Object.assign({}, ATL_ENTRY, { leave_out: [null, { kind: "" }, "x", { reason: "r" }] }), d, ATL_META), ["atl-c", "atl-j", "atl"]);
});

test("libProblems (#460): only a left-out token bound is the entry's reason; a scoped pair starts the Jira one with no choice to make", () => {
  assert.deepStrictEqual(libProblems(ATL_ENTRY, proj({ tokens: ["atl-c"] }), ATL_META), [{ code: "token_kind", text: ATL_REASON }]);
  assert.strictEqual(libPhoneProblemText(libProblems(ATL_ENTRY, proj({ tokens: ["atl-c"] }), ATL_META)[0]), ATL_REASON);
  assert.deepStrictEqual(libProblems(ATL_ENTRY, proj({ tokens: ["atl-c", "atl-j"] }), ATL_META), [], "one candidate: nothing to choose");
  assert.strictEqual(libProblems(ATL_ENTRY, proj({ tokens: [] }), ATL_META)[0].code, "credential", "none bound: needs a token, as ever");
  // A saved choice that is the left-out token alone: its own line by its tick, no second line at the entry.
  const only = Object.assign({}, proj({ tokens: ["atl-c"] }), { tokens_chosen: ["atl-c"] });
  assert.deepStrictEqual(libProblems(ATL_ENTRY, only, ATL_META), [{ code: "token_kind", token: "atl-c", text: ATL_REASON }]);
  // Beside a token that starts, it is its own line and the other loads.
  const mixed = Object.assign({}, proj({ tokens: ["atl-c", "atl-j"] }), { tokens_chosen: ["atl-c", "atl-j"] });
  assert.deepStrictEqual(libProblems(ATL_ENTRY, mixed, ATL_META), [{ code: "token_kind", token: "atl-c", text: ATL_REASON }]);
  // The group draws that name as a ticked row with its line, so unticking ends the problem.
  const g = libTokenGroup(ATL_ENTRY, mixed, ATL_META);
  assert.deepStrictEqual(g.rows, ["atl-j", "atl-c"]);
  assert.deepStrictEqual(g.stale, [{ code: "token_kind", token: "atl-c", text: ATL_REASON }]);
});
