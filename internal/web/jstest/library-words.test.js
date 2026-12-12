"use strict";
// Library 1a Task 24: what a person reads in the Library screens is sentence case and in the product's words, and the Library scripts
// work as the browser runs them (classic scripts in one global scope, no require, no module).
//   (a) every user-visible literal of librarymodel.js, librarypage.js, pfv-library.js, the Library text of index.html and the Library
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

// Proper nouns that stay capitalised inside a sentence: the brief's list plus Websites (the block's name). "Library" is not one: the
// design's words say "the library" in lowercase mid-sentence, and the block or tab name only ever opens a line.
const PROPER = new Set(["CuliBox", "MCP", "Sentry", "Grafana", "Atlassian", "Jira", "Confluence", "Claude", "Websites"]);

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

const OWN = ["librarymodel.js", "librarypage.js", "pfv-library.js"];
// The Library strings the screens added to older files: the literals that mention the Library, a skill or the token choice.
const ADDED = { "accessmodel.js": /library|skill|token it uses|your own Claude setup|a token for|credential store locked|through CuliBox/i, "spawnpreview.js": /library|skill/i, "profileform.js": /library/i, "profileview.js": /library|nothing turned on/i };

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
  for (const w of ["Add skills to the library?", "Not in the library.", "Save or discard the library change first", "No project uses it.", "Where is it?", "Token", "a token for ", "Add the token ", " for ", "credential store locked", "through CuliBox"]) {
    assert.ok(all.includes(w), w + " is a checked literal");
  }
});

test("(a) every user-visible literal of the Library screens is sentence case", () => {
  const hits = [];
  for (const [f, s] of checked()) {
    const caps = capitalised(s);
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

// (c) The page's classic scripts share one global scope and have no require: load the five Library-related ones as index.html orders them.
function pageOrder(files) {
  const order = [...read("index.html").matchAll(/<script src="\/([a-z-]+\.js)"/g)].map((m) => m[1]);
  return order.filter((f) => files.includes(f));
}

test("(c) the Library scripts run in index.html order in one vm context with no require and no module, and the model functions throw no ReferenceError", () => {
  const files = ["accessmodel.js", "librarymodel.js", "spawnpreview.js", "librarypage.js", "pfv-library.js"];
  const order = pageOrder(files);
  assert.deepStrictEqual([...order].sort(), [...files].sort(), "all five are page scripts");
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
  const sum = run('reachSummary({ tier: "box", profile: { name: "p" }, library: { mcp: ["grafana"], skills: ["pre-flight"], left_out: [{ kind: "skill", name: "tf", code: "host_skill" }] } })');
  const texts = sum.map((p) => p.t);
  assert.ok(texts.includes("library: 1 MCP server, 1 skill"), JSON.stringify(texts));
  assert.ok(texts.includes("1 skill left out"), JSON.stringify(texts));
});

// (d) the specificity list of phone-handback-css.test.js (a kit-style link needs a selector heavier than .btn).
test("(d) the specificity list holds the Library's link selectors", () => {
  const src = fs.readFileSync(path.join(__dirname, "phone-handback-css.test.js"), "utf8");
  for (const sel of ["#page-host > #settings-modal.as-page #pfv .lib-need .pfv-link", "#ask-modal .lib-kvs .link"]) {
    assert.ok(src.includes('"' + sel + '"'), sel + " is in the places list");
  }
});
