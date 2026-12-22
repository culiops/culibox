"use strict";
// Library 1a Task 24: what a person reads in the Library screens is sentence case and in the product's words, and the Library scripts
// work as the browser runs them (classic scripts in one global scope, no require, no module).
//   (a) every user-visible literal of librarymodel.js, librarypage.js, libraryupdates.js, pfv-library.js, the Library text of index.html and the Library
//       strings added to accessmodel.js, spawnpreview.js and profileform.js is sentence case;
//   (b) none says "profile" (vocab-sweep.test.js scans these files too) or an old network word (websites-words.test.js);
//   (c) the scripts run in one vm context in index.html order with no require/module and the model functions throw no ReferenceError;
//   (d) the specificity list of phone-handback-css.test.js holds the Library's link selectors.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// literals: every quoted or template string of a script, comments stripped (a template's ${...} holes become a space).
function literals(src) {
  const noComments = src.replace(/^\s*\/\/.*$/gm, "").replace(/\s\/\/ [^\n"'`]*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
  const out = [];
  for (const m of noComments.matchAll(/"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)'|`((?:[^`\\]|\\.)*)`/g)) {
    if (m[1] !== undefined) out.push(m[1]);
    else if (m[2] !== undefined) out.push(m[2]);
    else out.push(m[3].replace(/\$\{[^}]*\}/g, " "));
  }
  return out;
}

// A literal is shown to a person when it holds a space or opens with a capital: the rest is a class name, a tag, a key or a path.
const shown = (s) => /[A-Za-z]/.test(s) && !/^\/api\//.test(s) && !/^https?:\/\//.test(s) && (/\s/.test(s) || /^[A-Z]/.test(s));

// Proper nouns that stay capitalised inside a sentence: the brief's list plus Websites (the block's name) and Code (Claude Code, slice 2: "Claude Code plugin"). "Library" is not one: the
// design's words say "the library" in lowercase mid-sentence, and the block or tab name only ever opens a line.
const PROPER = new Set(["CuliBox", "MCP", "Sentry", "Grafana", "Atlassian", "Jira", "Confluence", "Claude", "Code", "Websites", "Apps"]);

// capitalised: the words of a literal that are capitalised where a sentence does not start. A segment starts at the literal's start and
// after ". ", "? ", "! ", an em dash or the middle dot the row values use ("MCP grafana · Skills pre-flight").
function capitalised(s) {
  const bad = [];
  for (const seg of s.split(/(?:[.?!]\s+|\s—\s|\s·\s)/)) {
    seg.split(/\s+/).forEach((w, i) => {
      const word = w.replace(/^[^A-Za-z]+|[^A-Za-z]+$/g, "");
      if (i === 0 || !/^[A-Z]/.test(word) || PROPER.has(word)) return;
      bad.push(word);
    });
  }
  return bad;
}

// sentenceLike: a literal that is a whole sentence or question (not a fragment a line is built from): it must open with a capital.
const sentenceLike = (s) => /^[A-Za-z]/.test(s) && /[a-z]/.test(s) && /\s/.test(s) && /[.?…]$/.test(s.trim()) && s.trim().split(/\s+/).length >= 3;

const OWN = ["librarymodel.js", "librarypage.js", "libraryupdates.js", "libraryplugins.js", "libraryhost.js", "libraryfolders.js", "pfv-library.js"];
// Link labels that name a tab: "Library" is deliberately not a PROPER word (a sentence says "the library"), but the label of the Health
// row's link is the tab's name, which is capitalised. Exactly this literal and no wider list (1c, ruling C5).
const TAB_LINK_LABELS = new Set(["Open Library"]);
// P34's way on, whose last word is the tab's name (founder 2026-12-15, final text). Exactly this literal.
// Library slice 2 Part B (R28): Q6's second sentence names the way there, Settings, Library, Add from this machine (a tab, a tab, a button);
// Q7 names CLAUDE.md, a file; Q8 names the Library tab and the button. Approved verbatim (founder 2026-12-15). Exactly these literals.
const FIXED_WORDS = new Set([
  "; add it on its own in the Library",
  "Add them in Settings, Library, Add from this machine.",
  "Add it in Settings, Library, Add from this machine.",
  "Add them on a computer in Settings, Library, Add from this machine.",
  "Add it on a computer in Settings, Library, Add from this machine.",
  "Bring my own CLAUDE.md, settings, agents and commands into boxes",
  "Skills, MCP servers and plugins now come from the Library. Add yours with Add from this machine.",
  // Host review rework (RW4, DRAFT words for the founder): the second sentence of the line for the items that cannot be added names the same
  // way there as Q6's.
  "Settings, Library, Add from this machine says why.",
  "On a computer, Settings, Library, Add from this machine says why.",
  // Slice 3a, W20 and W20p, and the name of the VM folders link: "VM" is capitals wherever it stands. Exactly these literals.
  "Not shared with the box VM, so a box can't read it.",
  "Added to the box VM folders but not applied yet, so a box can't read it.",
  "Open VM folders",
]);
// The Library strings the screens added to older files: the literals that mention the Library, a skill or the token choice.
// accessmodel.js: "of your own" and "no longer come(s) along" are Q6's and N3's (slice 2 Part B); accounts.js: the tick's words, Q7 and Q8 (slice 2 Part B).
const ADDED = { "accessmodel.js": /library|skill|tokens? it uses|choose tokens|your own|no longer come|a token for|credential store locked|through CuliBox/i, "spawnpreview.js": /library|skill/i, "profileform.js": /library/i, "profileview.js": /library|nothing turned on/i, "accounts.js": /library|claude\.md/i };

function checked() {
  const out = [];
  for (const f of OWN) for (const s of literals(read(f)).filter(shown)) out.push([f, s]);
  for (const [f, re] of Object.entries(ADDED)) for (const s of literals(read(f)).filter((x) => shown(x) && re.test(x))) out.push([f, s]);
  return out;
}

// htmlLibraryText: the text nodes of the Library's markup in index.html (its tab, its panel, the project editor's block).
function htmlLibraryText() {
  const html = read("index.html").replace(/<script[\s\S]*?<\/script>/g, "");
  const parts = [
    html.match(/<button[^>]*data-tab="library"[^>]*>[\s\S]*?<\/button>/),
    html.match(/<div id="pf-lib-block">[\s\S]*?<div id="pf-lib-list"><\/div>\s*<\/div>/),
    html.match(/<div[^>]*id="library"[^>]*>[\s\S]*?<div class="dlg-err" id="library-err"><\/div>/),
  ];
  assert.ok(parts.every(Boolean), "the Library's three index.html parts are found");
  return parts.map((m) => m[0].replace(/<[^>]*>/g, "\n")).join("\n").split("\n").map((l) => l.trim()).filter(Boolean);
}

test("(a) the Library's own scripts show literals", () => {
  const seen = checked();
  for (const f of [...OWN, ...Object.keys(ADDED)]) assert.ok(seen.some((x) => x[0] === f), f + " has checked literals (the scan finds them)");
  // The scan finds the words the design fixes.
  const all = seen.map((x) => x[1]);
  for (const w of ["Add skills to the library?", "Not in the library.", "Save or discard the library change first", "No project uses it.", "Where is it?", "Token", "a token for ", "Add the token ", " for ", "credential store locked", "through CuliBox",
    " of your own ", " no longer come along.", "Add them in Settings, Library, Add from this machine.", "Bring my own CLAUDE.md, settings, agents and commands into boxes",
    "Skills, MCP servers and plugins now come from the Library. Add yours with Add from this machine.",
    "1 of your own items no longer comes along and cannot be added yet.", "1 more of your own items no longer comes along and cannot be added yet.",
    " of your own items no longer come along and cannot be added yet.", " more of your own items no longer come along and cannot be added yet.",
    "Settings, Library, Add from this machine says why.", "On a computer, Settings, Library, Add from this machine says why."]) {
    assert.ok(all.includes(w), w + " is a checked literal");
  }
});

test("(a) every user-visible literal of the Library screens is sentence case", () => {
  const hits = [];
  for (const [f, s] of checked()) {
    const caps = TAB_LINK_LABELS.has(s) || FIXED_WORDS.has(s) ? [] : capitalised(s);
    if (caps.length) hits.push(f + ": " + JSON.stringify(s) + " has capitalised " + caps.join(", "));
    if (sentenceLike(s) && !/^[A-Z]/.test(s.trim())) hits.push(f + ": " + JSON.stringify(s) + " is a sentence that does not open with a capital");
  }
  assert.deepStrictEqual(hits, []);
});

test("(a) the Library text of index.html is sentence case", () => {
  const lines = htmlLibraryText();
  assert.ok(lines.includes("Library"));
  const hits = lines.filter((l) => capitalised(l).length || !/^[A-Z]/.test(l));
  assert.deepStrictEqual(hits, []);
});

test("(a) the check itself: it flags a Title Case word and a sentence that opens lowercase", () => {
  assert.deepStrictEqual(capitalised("Add To Library"), ["To", "Library"]);
  assert.deepStrictEqual(capitalised("Not in the Library."), ["Library"]);
  assert.deepStrictEqual(capitalised("Removing it turns it off. It is on in: Grafana"), []);
  assert.deepStrictEqual(capitalised("MCP grafana · Skills pre-flight"), []);
  assert.deepStrictEqual(capitalised("Add a Skill"), ["Skill"]);
  assert.strictEqual(sentenceLike("remove it from the library?"), true);
  assert.strictEqual(sentenceLike("none needed"), false);
});

test("(b) no Library literal or index.html text says profile or an old network word", () => {
  const PROFILE = /\bprofiles?\b/i;
  const OLD = /allowed hosts|extra hosts|also reachable|\bdomains?\b|\ballowlist\b/i;
  const texts = checked().map((x) => x[0] + ": " + x[1]).concat(htmlLibraryText().map((l) => "index.html: " + l));
  assert.deepStrictEqual(texts.filter((t) => PROFILE.test(t) || OLD.test(t)), []);
  // The whole files too, not only the Library lines of the older ones (vocab-sweep.test.js and websites-words.test.js scan them as well).
  for (const f of OWN) for (const s of literals(read(f))) {
    if (/^\/api\//.test(s)) continue;
    assert.ok(!PROFILE.test(s) && !OLD.test(s), f + ": " + s);
  }
});

// (c) The page's classic scripts share one global scope and have no require: load the Library-related ones as index.html orders them.
function pageOrder(files) {
  const order = [...read("index.html").matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  return order.filter((f) => files.includes(f));
}

test("(c) the Library scripts run in index.html order in one vm context with no require and no module, and the model functions throw no ReferenceError", () => {
  const files = ["accessmodel.js", "librarymodel.js", "spawnpreview.js", "libraryfolders.js", "librarypage.js", "libraryupdates.js", "libraryplugins.js", "libraryhost.js", "pfv-library.js"];
  const order = pageOrder(files);
  assert.deepStrictEqual([...order].sort(), [...files].sort(), "all nine are page scripts");
  assert.ok(order.indexOf("libraryplugins.js") < order.indexOf("libraryhost.js"), "libraryhost.js loads after libraryplugins.js");
  assert.ok(order.indexOf("librarypage.js") < order.indexOf("libraryupdates.js"), "libraryupdates.js loads after librarypage.js");
  assert.ok(order.indexOf("libraryupdates.js") < order.indexOf("libraryplugins.js"), "libraryplugins.js loads after libraryupdates.js");
  assert.ok(order.indexOf("libraryplugins.js") < order.indexOf("librarymodel.js"), "libraryplugins.js loads before librarymodel.js, which reads its words by bare name");
  // The one bare name a script calls as it loads: profilepage.js' editor table (it is not one of the five; the real page has it first).
  const ctx = vm.createContext({ pfvRegisterEditor: () => {} });
  for (const f of order) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  assert.strictEqual(vm.runInContext("typeof module + typeof require", ctx), "undefinedundefined", "no module system in the context");
  const run = (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx));
  const entries = JSON.stringify([
    { name: "grafana", kind: "mcp", origin: "shipped", source: { type: "image" }, version: { label: "2.3.0" }, scripts: 0, on_in: [], every_box: true },
    { name: "pre-flight", kind: "skill", origin: "added", source: { type: "git", repo: "github.com/o/r", path: "skills/pre-flight" }, version: { commit: "a1b2c3d" }, scripts: 2, on_in: ["infra-prod"] },
  ]);
  const rows = run("libRowsFor(" + entries + ', "skill")');
  assert.strictEqual(rows.length, 1);
  assert.strictEqual(rows[0].name, "pre-flight");
  assert.strictEqual(run("libRowsFor(" + entries + ', "mcp")')[0].on, "every box");
  assert.strictEqual(run("libCount(1, 2)"), "library: 1 MCP server, 2 skills");
  assert.strictEqual(run('libCount(["a"], [])'), "library: 1 MCP server");
  assert.strictEqual(run("libReachValue([\"grafana\"], [\"pre-flight\"])"), "MCP grafana · Skills pre-flight");
  assert.strictEqual(run('mcpLineText({ name: "sentry", code: "credential", provider: "Atlassian" }, false)'), "sentry — needs an Atlassian token");
  assert.strictEqual(run('mcpLineText({ name: "x", code: "host_skill" }, false)'), "x — your own Claude setup has a skill with this name");
  assert.strictEqual(run('accArticle("Sentry") + accArticle("Atlassian")'), "aan");
  const probs = run('libProblems({ name: "sentry", kind: "mcp", provider: "sentry", provider_label: "Sentry", source: { type: "image" } }, { tokens: [] }, [])');
  assert.strictEqual(probs[0].code, "credential");
  assert.strictEqual(probs[0].text, "Needs a Sentry token in this project.");
  // reachSummary reads libCount, mcpLeftOutLines and skillLeftOutWord by bare name (a function declaration is a property of the global).
  const sum = run('reachSummary({ tier: "box", profile: { name: "p" }, library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: ["pre-flight"], left_out: [{ kind: "skill", name: "tf", code: "host_skill" }] } })');
  const texts = sum.map((p) => p.t);
  assert.ok(texts.includes("library: 1 MCP server, 1 skill"), JSON.stringify(texts));
  assert.ok(texts.includes("1 skill left out"), JSON.stringify(texts));
  // Slice 2 Part B: reachSummary and reachRows read notCarriedLines and notCarriedSum (accessmodel.js) by bare name too (Q6, N3).
  const nc = run('reachSummary({ tier: "box", profile: { name: "p" }, library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [], not_carried: { skills: 2, mcp: 0, plugins: 1 } } })');
  assert.deepStrictEqual(nc[nc.length - 1], { t: "3 of your own no longer come along", tone: "warn", closed: true });
  const ncLib = run('reachLibrary({ tier: "box", desktop: true, library: { mcp: [{ name: "grafana", entry: "grafana" }], skills: [], left_out: [], not_carried: { skills: 2 } } })');
  assert.deepStrictEqual(ncLib.lines.lines.map((l) => l.text), ["2 of your own skills no longer come along. Add them in Settings, Library, Add from this machine."]);
  // RW2: the line for the items that cannot be added, read by bare name in the same scope.
  const ncBlocked = run('reachLibrary({ tier: "box", desktop: true, library: { mcp: [], skills: [], left_out: [], not_carried: { skills: 2, mcp_blocked: 1 } } })');
  assert.deepStrictEqual(ncBlocked.lines.lines.map((l) => l.text), ["2 of your own skills no longer come along. Add them in Settings, Library, Add from this machine.",
    "1 more of your own items no longer comes along and cannot be added yet. Settings, Library, Add from this machine says why."]);
  const ncBlockedSum = run('reachSummary({ tier: "box", profile: { name: "p" }, library: { mcp: [], skills: [], left_out: [], not_carried: { mcp_blocked: 1, plugins_blocked: 1 } } })');
  assert.deepStrictEqual(ncBlockedSum[ncBlockedSum.length - 1], { t: "2 of your own no longer come along", tone: "warn", closed: true });
  // libraryupdates.js (1c): the row, the nav count and the Health row, as the page calls them, with the version label read by librarymodel.js
  // by bare name (libuVersionLabel).
  const NOW = Date.parse("2026-12-12T10:00:00Z");
  const cell = run("libuCell(" + JSON.stringify({
    name: "incident-notes", kind: "skill", origin: "added", source: { type: "git", repo: "github.com/o/r", path: "skills/incident-notes" },
    version: { commit: "a1b2c3d4e5f6", tag: "v1.3.2", seen: "2026-11-12T10:00:00Z" },
    update: { state: "offer", review: false, to: { commit: "b2c3d4e5f6a1", tag: "v1.4.0", seen: "2026-12-01T10:00:00Z" } },
  }) + ", " + NOW + ")");
  assert.strictEqual(cell.chip, "Update available");
  assert.strictEqual(cell.chipVersion, "v1.4.0");
  assert.strictEqual(cell.action, "update");
  assert.strictEqual(run('libuCount({ on: true, offers: 2 })'), 2);
  assert.strictEqual(run("libuCountLabel(1)"), "1 update available");
  assert.deepStrictEqual(run('libuHealthRow({ on: true, offers: 2, look: 0, entries: 7 })'), { k: "Library", v: "2 updates available", link: "Open Library" });
  assert.strictEqual(run('libuHealthRow({ entries: 0 })'), null);
  assert.strictEqual(run("libuMcpHeadLine()"), "Servers from CuliBox are updated with CuliBox.");
  assert.strictEqual(run('libuStep2Row(null, "").k'), "Updates");
  // libraryplugins.js (slice 2): the plugin row's words come from it by bare name, and its own functions run with no require.
  const plug = run("libRowsFor(" + JSON.stringify([{ name: "deploy-tools", kind: "plugin", origin: "added", description: "Checks a release", source: { type: "git", repo: "https://github.com/o/r" }, version: { label: "v2.3.0" }, plugin: { hooks: ["PreToolUse"], manifest: true }, on_in: [] }]) + ', "plugin")')[0];
  assert.deepStrictEqual([plug.sub, plug.chip, plug.actions], ["Claude Code plugin · Checks a release", "has hooks", ["view", "remove"]]);
  assert.strictEqual(run('libp2Sentence({ runs: true })').slice(0, 24), "This plugin runs its own");
  assert.deepStrictEqual(run('libp2WhichRows({ plugins: [{ name: "a", ok: true, taken: true }], skills: 2 })').map((r) => r.sub), ["The library already has an entry named a.", ""]);
  assert.strictEqual(run('libRowVersion({ kind: "skill", origin: "added", source: { type: "git" }, version: { commit: "a1b2c3d4e5f6", tag: "v1.3.2" } }).version'), "v1.3.2");
});

// (e) libraryupdates.js (1c Task 14): every word the file shows is its row of the plan's Words table (docs/handover/box/2026-12-11-library-1c-plan.md,
// W1-W36 that live in JS; W14, W37-W39 are Go constants the server sends). The expected texts below are typed from the plan, not read from the code.
const U = require("../static/libraryupdates.js");
const W = [
  // [row, constant, arguments, the text]
  ["W1", "LIBU_CHIP", null, "Update available"],
  ["W2", "LIBU_UPDATE", null, "Update"],
  ["W3", "LIBU_UPDATE_REVIEW", null, "Update…"],
  ["W4", "LIBU_GO_BACK_LINK", null, "Go back to the previous version"],
  ["W5", "LIBU_SOURCE_CHANGED", null, "The source changed. The version you have still works; check before updating."],
  ["W6", "LIBU_UNREACHABLE", null, "could not check for updates"],
  ["W7", "LIBU_MCP_HEAD", null, "Servers from CuliBox are updated with CuliBox."],
  ["W10", "LIBU_SEEN", ["v0.9.1", "3 days ago"], "v0.9.1 seen 3 days ago."],
  ["W10", "LIBU_OFFERED_ON", ["24 Dec"], "Offered on 24 Dec."],
  ["W11", "LIBU_SEEN_TODAY", null, "today"],
  ["W11", "LIBU_SEEN_ONE_DAY", null, "1 day ago"],
  ["W10", "LIBU_SEEN_DAYS", [3], "3 days ago"],
  ["W11", "LIBU_OFFERED_SOON", null, "Offered soon."],
  ["W11", "LIBU_OFFERED_ON", ["3 Jan 2027"], "Offered on 3 Jan 2027."],
  ["W12", "LIBU_NEWER", null, "A newer version"],
  ["W13", "LIBU_UPDATED_TODAY", null, "Updated today"],
  ["W13", "LIBU_UPDATED_ONE_DAY", null, "Updated 1 day ago"],
  ["W13", "LIBU_UPDATED_DAYS", [2], "Updated 2 days ago"],
  ["W14", "LIBU_CANNOT_OFFER", ["v0.5.0", "its skill is no longer in the same folder"], "v0.5.0 cannot be offered: its skill is no longer in the same folder."],
  ["W15", "LIBU_NEW_TITLE", ["incident-notes"], "What is new in incident-notes"],
  ["W16", "LIBU_FROM_TO", ["v1.3.2", "v1.4.0"], "v1.3.2 → v1.4.0"],
  ["W17", "LIBU_NEW_SCRIPT", ["scripts/plan-summary.sh"], "New script: scripts/plan-summary.sh"],
  ["W18", "LIBU_CHANGED_SCRIPT", ["scripts/plan-summary.sh"], "Changed script: scripts/plan-summary.sh"],
  ["W19", "LIBU_NEW_TOOLS", ["read, grep"], "New setting: runs these tools without asking: read, grep"],
  ["W20", "LIBU_CHANGED_TOOLS", ["read, grep"], "Changed setting: runs these tools without asking: read, grep"],
  ["W21", "LIBU_NEW_SETTING", ["model"], "New setting: model"],
  ["W22", "LIBU_CHANGED_SETTING", ["model"], "Changed setting: model"],
  ["W23", "LIBU_REMOVED_SETTING", ["model"], "Removed setting: model"],
  // Slice 2, Task 11 (a plugin's items; all draft, "T11"). W24 is 1c's own word, now used.
  ["W24", "LIBU_NEW_MCP", ["grafana"], "Adds an MCP server: grafana"],
  ["T11", "LIBU_CHANGED_MCP", ["grafana"], "Changes an MCP server: grafana"],
  ["T11", "LIBU_REMOVED_MCP", ["grafana"], "Removes an MCP server: grafana"],
  ["T11", "LIBU_NEW_HOOK", ["pre-tool", "deny.sh"], "Adds a hook: pre-tool: deny.sh"],
  ["T11", "LIBU_NEW_HOOK", ["stop", ""], "Adds a hook: stop"],
  ["T11", "LIBU_CHANGED_HOOK", ["stop"], "Changes a hook: stop"],
  ["T11", "LIBU_REMOVED_HOOK", ["stop"], "Removes a hook: stop"],
  ["T11", "LIBU_NEW_PROGRAM", ["bin/tool"], "Starts a new program: bin/tool"],
  ["T11", "LIBU_REMOVED_LSP", ["go"], "Removes a language server: go"],
  ["T11", "LIBU_NEW_PART", ["command", "deploy/run", "allowed-tools", ""], "Adds command deploy/run with settings: allowed-tools"],
  ["T11", "LIBU_NEW_PART", ["command", "deploy/run", "allowed-tools", "read, grep"], "Adds command deploy/run with settings: allowed-tools; runs these tools without asking: read, grep"],
  ["W25", "LIBU_TEXT_TOO", null, "Everything else that changed is text."],
  ["W26", "LIBU_USED_BY", [["infra-prod", "notes"]], "Used by: infra-prod, notes. Sessions that are running keep the version they started with."],
  ["W27", "LIBU_USED_BY_NONE", null, "No project uses it."],
  ["W28", "LIBU_CANCEL", null, "Cancel"],
  ["W28", "LIBU_CONFIRM_UPDATE", null, "Update"],
  ["W29", "LIBU_CONFIRM_TITLE", ["incident-notes", "v1.4.0"], "Update incident-notes to v1.4.0?"],
  ["W29", "LIBU_CONFIRM_TEXT_ONLY", null, "Only its text changed."],
  ["W30", "LIBU_BACK_TITLE", ["v1.3.2"], "Go back to v1.3.2?"],
  ["W30", "LIBU_GO_BACK", null, "Go back"],
  ["W31", "LIBU_OFF_LINE", null, "Updates are not checked. It is turned off in config.json."],
  ["W32", "LIBU_COUNT_LABEL", [2], "2 updates available"],
  ["W32", "LIBU_COUNT_LABEL", [1], "1 update available"],
  ["W33", "LIBU_HEALTH_NAME", null, "Library"],
  ["W34", "LIBU_HEALTH_OFFERS", [2], "2 updates available"],
  ["W34", "LIBU_HEALTH_OFFERS", [1], "1 update available"],
  ["W34", "LIBU_HEALTH_OFF", null, "Updates are not checked"],
  ["W34", "LIBU_HEALTH_OK", null, "Up to date"],
  ["W34", "LIBU_OPEN_LIBRARY", null, "Open Library"],
  ["W35", "LIBU_HEALTH_LOOK", [1], "1 skill needs a look"],
  ["W35", "LIBU_HEALTH_LOOK", [2], "2 skills need a look"],
  ["W36", "LIBU_STEP2_NAME", null, "Updates"],
  ["W36", "LIBU_STEP2_TAGS", null, "Newer versions, each after a 14-day wait"],
  ["W36", "LIBU_STEP2_BRANCH", ["main"], "Changes to main, after a 14-day wait"],
  ["W36", "LIBU_STEP2_FIXED", null, "None: this address names one fixed version"],
  ["W8", "dates", null, "12 Nov 2026"],
  ["1a", "LIBU_VIEW", null, "View"],
];
const wText = (c, args) => (args === null ? U[c] : U[c](...args));

test("(e) every LIBU_ word of libraryupdates.js is its Words-table row, exactly", () => {
  const hits = [];
  for (const [row, c, args, want] of W) {
    if (c === "dates" || c === "LIBU_VIEW") continue; // W8's months are the next test; View is 1a's word and is a literal of the file
    assert.ok(c in U, c + " is exported");
    const got = wText(c, args);
    if (got !== want) hits.push(row + " " + c + ": " + JSON.stringify(got) + " != " + JSON.stringify(want));
  }
  assert.deepStrictEqual(hits, []);
});

test("(e) every exported LIBU_ word has a row in the table", () => {
  const known = new Set(W.map((r) => r[1]));
  const missing = Object.keys(U).filter((k) => /^LIBU_/.test(k) && !known.has(k));
  assert.deepStrictEqual(missing, []);
});

test("(e) every user-visible literal of libraryupdates.js is a piece of a Words-table row", () => {
  // The literals a row is built from are pieces of its text; W8's month names and 1a's View are rows too. What is left is not a word a
  // person reads: the strict-mode line, the file a View opens (a path, not a sentence) and two class names (each with its reason).
  const NOT_WORDS = new Map([
    ["use strict", "the script's strict-mode line"],
    ["SKILL.md", "the file View opens (a path the server resolves), not shown as a sentence"],
    ["lib-kvs lib-news", "a class name"],
    ["t-md lib-warn", "a class name"],
  ]);
  const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  const rows = W.filter((r) => r[1] !== "dates" && r[1] !== "LIBU_VIEW").map((r) => wText(r[1], r[2]));
  rows.push("View", "What is new", ...months); // 1a's View, the dialog's own name inside W15, and W8's months (libuDateLabel)
  const strays = literals(read("libraryupdates.js")).filter(shown).filter((lit) => !NOT_WORDS.has(lit) && !rows.some((r) => r.includes(lit)));
  assert.deepStrictEqual(strays, []);
});

test("(e) the words of W1-W36 are sentence case, in the product's vocabulary (no profile, commit, tag, SHA, diff)", () => {
  const FORBIDDEN = [/\bprofiles?\b/i, /\bcommit\b/i, /\btag\b/i, /\bSHA\b/i, /\bdiff\b/i];
  const hits = [];
  for (const [row, c, args, want] of W) {
    if (c === "dates") continue;
    const t = c === "LIBU_VIEW" ? want : wText(c, args); // View is 1a's word, a literal of the file rather than a constant
    for (const re of FORBIDDEN) if (re.test(t)) hits.push(row + " " + c + " " + JSON.stringify(t) + " matches " + re);
    if (TAB_LINK_LABELS.has(t)) continue;
    // Proper words inside the table's own sample texts: a name or a version the page fills in (the samples use none that is capitalised).
    // A date's month is capitalised data (W8's "24 Dec"), not a word of the sentence.
    const caps = capitalised(t.replace(/\d+ [A-Z][a-z]{2}\b/g, "date"));
    if (caps.length) hits.push(row + " " + c + " " + JSON.stringify(t) + " has capitalised " + caps.join(", "));
  }
  assert.deepStrictEqual(hits, []);
  // The month names of W8 are capitalised abbreviations in the middle of a date; the date is data, not a sentence.
  assert.strictEqual(U.libuDateLabel(new Date(2026, 10, 12, 12).toISOString()), "12 Nov 2026");
});

test("(e) the check itself: the forbidden-word patterns catch each word and not a longer one", () => {
  assert.ok(/\bcommit\b/i.test("the commit") && !/\bcommit\b/i.test("committed"));
  assert.ok(/\btag\b/i.test("a tag name") && !/\btag\b/i.test("tagged"));
  assert.ok(/\bSHA\b/i.test("the SHA") && /\bdiff\b/i.test("a diff") && /\bprofiles?\b/i.test("profiles"));
  assert.ok(TAB_LINK_LABELS.size === 1 && TAB_LINK_LABELS.has("Open Library"), "the link-label exception is exactly one label");
});

// (f) libraryplugins.js (slice 2): its words are a Words-table row each (library-plugins.test.js pins the texts); here, no placeholder is left in
// a literal (a `<name>` shown to a person), and the literals the file shows are sentence case (test (a) scans it through OWN).
test("(f) no literal of libraryplugins.js shows a placeholder such as <name>", () => {
  const hits = literals(read("libraryplugins.js")).filter((s) => /<[a-z][a-z-]*>/i.test(s));
  assert.deepStrictEqual(hits, []);
  assert.ok(checked().some((x) => x[0] === "libraryplugins.js" && x[1] === "Claude Code plugin"), "the scan finds P2 in libraryplugins.js");
});

// (d) the specificity list of phone-handback-css.test.js (a kit-style link needs a selector heavier than .btn).
test("(d) the specificity list holds the Library's link selectors", () => {
  const src = fs.readFileSync(path.join(__dirname, "phone-handback-css.test.js"), "utf8");
  for (const sel of ["#page-host > #settings-modal.as-page #pfv .lib-need .pfv-link", "#ask-modal .lib-kvs .link"]) {
    assert.ok(src.includes('"' + sel + '"'), sel + " is in the places list");
  }
});
