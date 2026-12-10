"use strict";
// librarypage.js: Settings > Library (mock D1) against the fake DOM, and the pieces around it (index.html's tab and panel, the head's
// copy, shell.js calling the loader, desktop.css's Library rules, phone.css hiding the tab). The page's scripts run in a vm context
// with NO require: the way the browser runs them (the model's bare-name reads of accessmodel.js must resolve there).
// The fixture is the mock's (docs/handover/box/2026-12-10-library-mockups/inject.js): the DOM must show its cells.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const HTML = read("index.html");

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
const HOST = { skills: 18, mcp: 3 };
const VIEW = { entries: ENTRIES, host: HOST };

// One page: the panel's nodes, the page's globals, and the scripts the Library leans on, in one shared global scope. No `module` and
// no `require` in the context.
function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const byId = {};
  for (const id of ["library-body", "library-err"]) { const n = doc.createElement("div"); n.id = id; byId[id] = n; }
  doc.getElementById = (id) => byId[id] || null;
  const box = Object.assign({
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON,
    apiCalls: [], pending: [],
    api: async (p) => { box.apiCalls.push(p); return VIEW; },
    pendingRegion: (container, text) => { const rec = { container, text, done: 0 }; box.pending.push(rec); return () => { rec.done++; }; },
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["accessmodel.js", "librarymodel.js", "librarypage.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, body: byId["library-body"], err: byId["library-err"], lex: (name) => vm.runInContext(name, ctx) };
}

const classes = (n) => n.className.split(/\s+/).filter(Boolean);
// The text nodes of a node (not its element children: the chip, the <wbr>).
const ownText = (n) => n.children.filter((c) => c instanceof Text).map((c) => c.textContent).join("");
const tick = () => new Promise((r) => setImmediate(r));

// One cell as the user sees it.
function cellOf(td) {
  const main = td.children[0];
  const sub = td.children[1];
  return {
    muted: classes(td).includes("muted"),
    main: main.textContent, mainMono: classes(main).includes("mono"),
    sub: sub ? ownText(sub) : null, subMono: sub ? classes(sub).includes("mono") : null,
    chip: sub && sub.querySelector("span.chip") ? sub.querySelector("span.chip").textContent : null,
  };
}
const rowsOf = (sec) => sec.querySelectorAll("tbody.crow").map((tb) => {
  const tr = tb.children[0];
  return { cells: tr.children.slice(0, 4).map(cellOf), actions: tr.children[4].querySelectorAll("button"), act: tr.children[4] };
});

test("loadLibrary asks GET /api/library once and draws two sections, MCP servers then Skills, with their glyphs and counts", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(p.box.apiCalls, ["/api/library"]);
  const secs = p.body.children;
  assert.deepStrictEqual(secs.slice(0, 2).map((s) => s.tag), ["section", "section"]);
  assert.deepStrictEqual(secs.slice(0, 2).map((s) => classes(s).join(" ")), ["sec ctab-sec", "sec ctab-sec"]);
  assert.deepStrictEqual(secs.slice(0, 2).map((s) => s.getAttribute("data-group")), ["mcp", "skills"]);
  assert.deepStrictEqual(secs.slice(0, 2).map((s) => s.getAttribute("aria-label")), ["MCP servers", "Skills"]);
  for (const [i, [title, glyph, count]] of [["MCP servers", "server", "5"], ["Skills", "puzzle", "3"]].entries()) {
    const head = secs[i].children[0];
    assert.deepStrictEqual(classes(head), ["sec-h", "card-head"]);
    const h2 = head.children[0];
    assert.strictEqual(h2.tag, "h2");
    assert.deepStrictEqual(classes(h2), ["t-md", "w-600"]);
    assert.strictEqual(h2.children[0].getAttribute("data-icon"), glyph, title + " glyph");
    assert.strictEqual(h2.children[0].getAttribute("width"), "16");
    assert.strictEqual(h2.textContent, title);
    assert.strictEqual(head.children[1].textContent, count, title + " count");
    assert.deepStrictEqual(classes(head.children[1]), ["chip", "tnum"]);
  }
});

test("each table has the head Name, From, Version, On in and an unnamed actions column, over one colgroup of five", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  for (const sec of p.body.children.slice(0, 2)) {
    const table = sec.children[1];
    assert.strictEqual(table.tag, "table");
    assert.deepStrictEqual(classes(table), ["ctab", "tbl"]);
    const cols = table.children[0];
    assert.strictEqual(cols.tag, "colgroup");
    assert.strictEqual(cols.children.length, 5);
    const ths = table.querySelectorAll("th");
    assert.deepStrictEqual(ths.map((t) => t.own), ["Name", "From", "Version", "On in", ""]);
    const last = ths[4];
    assert.strictEqual(last.textContent, "Actions");
    assert.deepStrictEqual(classes(last.children[0]), ["sr-only"], "the actions column is named for a screen reader only");
  }
});

test("the MCP rows are the mock's cells: name, description or host, From, Version, On in", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  const rows = rowsOf(p.body.children[0]);
  const c = (o) => Object.assign({ muted: false, mainMono: false, sub: null, subMono: null, chip: null }, o);
  assert.deepStrictEqual(rows.map((r) => r.cells), [
    [c({ main: "grafana", mainMono: true, sub: "Dashboards, metrics and logs from your Grafana", subMono: false }), c({ main: "CuliBox" }), c({ main: "2.3.0" }), c({ main: "infra-prod, culipulse" })],
    [c({ main: "sentry", mainMono: true, sub: "Errors and issues from Sentry", subMono: false }), c({ main: "CuliBox" }), c({ main: "0.49.0" }), c({ main: "culipulse" })],
    [c({ main: "atlassian", mainMono: true, sub: "Jira issues and Confluence pages", subMono: false }), c({ main: "CuliBox" }), c({ main: "0.23.1" }), c({ main: "no project", muted: true })],
    [c({ main: "playwright", mainMono: true, sub: "A browser the agent can drive", subMono: false }), c({ main: "CuliBox" }), c({ main: "0.0.83" }), c({ main: "every box" })],
    [c({ main: "docs-kb", mainMono: true, sub: "mcp.example-kb.com", subMono: true }), c({ main: "Added by you" }), c({ main: "live service", muted: true }), c({ main: "infra-prod" })],
  ]);
  // Only the added one has an action, and it is Remove… alone (an MCP server has no files to view).
  assert.deepStrictEqual(rows.map((r) => r.actions.map((b) => b.textContent)), [[], [], [], [], ["Remove…"]]);
});

test("the Skills rows are the mock's cells: a commit in mono, the repository sub-line, the chip for a script", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  const rows = rowsOf(p.body.children[1]);
  const c = (o) => Object.assign({ muted: false, mainMono: false, sub: null, subMono: null, chip: null }, o);
  assert.deepStrictEqual(rows.map((r) => r.cells), [
    [c({ main: "pre-flight", mainMono: true, sub: "Assess the risk of a production change before applying it", subMono: false }), c({ main: "CuliBox" }), c({ main: "3f9c2ab", mainMono: true }), c({ main: "infra-prod" })],
    [c({ main: "terraform-review", mainMono: true, sub: "github.com/example-org/agent-skills", subMono: true }), c({ main: "Added by you" }), c({ main: "a1b2c3d", mainMono: true }), c({ main: "infra-prod" })],
    [c({ main: "incident-notes", mainMono: true, sub: "github.com/example-org/agent-skills", subMono: true, chip: "runs 1 script" }), c({ main: "Added by you" }), c({ main: "a1b2c3d", mainMono: true }), c({ main: "no project", muted: true })],
  ]);
  assert.deepStrictEqual(rows.map((r) => r.actions.map((b) => b.textContent)), [[], ["View", "Remove…"], ["View", "Remove…"]]);
});

test("the chip is a .chip.chip-needs inside the .c-sub; a repository sub-line breaks after each slash with a <wbr>", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  const tds = p.body.children[1].querySelectorAll("tbody.crow").map((tb) => tb.children[0].children[0]);
  const sub = tds[2].children[1];
  assert.deepStrictEqual(classes(sub), ["c-sub", "mono"]);
  assert.deepStrictEqual(classes(sub.children[sub.children.length - 1]), ["chip", "chip-needs"]);
  assert.strictEqual(tds[1].querySelector("span.chip"), null, "no script, no chip");
  assert.strictEqual(sub.children.filter((n) => n.tag === "wbr").length, 2, "github.com/example-org/agent-skills: a break after each of the two slashes");
  const tf = tds[1].children[1];
  assert.deepStrictEqual(tf.children.map((n) => (n instanceof Text ? n.textContent : n.tag)), ["github.com/", "wbr", "example-org/", "wbr", "agent-skills"]);
  // The name is one unit (c-nm in c-main), so a chip never splits it.
  assert.deepStrictEqual(tds[0].children[0].children.map((n) => n.tag + "." + n.className), ["span.c-nm"]);
});

test("the buttons are named for their row, View is ghost and Remove… is the danger one, and each runs its Task 19 function with the entry", async () => {
  const p = page();
  const calls = [];
  p.box.libpView = (e) => calls.push(["view", e.name, e.kind]);
  p.box.libpRemove = (e) => calls.push(["remove", e.name, e.kind]);
  await p.lex("loadLibrary")();
  const skills = rowsOf(p.body.children[1]);
  const [view, remove] = skills[1].actions;
  assert.strictEqual(view.className, "btn btn-ghost btn-sm");
  assert.strictEqual(remove.className, "btn btn-danger btn-sm");
  assert.strictEqual(view.getAttribute("aria-label"), "View terraform-review");
  assert.strictEqual(remove.getAttribute("aria-label"), "Remove terraform-review");
  assert.strictEqual(view.type, "button");
  assert.strictEqual(remove.type, "button");
  view.click();
  remove.click();
  rowsOf(p.body.children[0])[4].actions[0].click();
  assert.deepStrictEqual(calls, [["view", "terraform-review", "skill"], ["remove", "terraform-review", "skill"], ["remove", "docs-kb", "mcp"]]);
  // The action cell is .ctab-act > .ent-act.
  assert.deepStrictEqual(classes(skills[1].act), ["ctab-act"]);
  assert.deepStrictEqual(classes(skills[1].act.children[0]), ["ent-act"]);
});

test("the stubs for the add, view and remove flows exist (Task 19 fills them) and do nothing", () => {
  const p = page();
  for (const f of ["libpAddStart", "libpView", "libpRemove"]) assert.strictEqual(typeof p.lex(f), "function", f);
  assert.doesNotThrow(() => { p.lex("libpAddStart")(); p.lex("libpView")({ name: "x" }); p.lex("libpRemove")({ name: "x" }); });
});

test("the foot line is drawn only when the host is present, and says 1 skill / 1 MCP server in the singular", async () => {
  const foot = (b) => b.children.filter((n) => classes(n).includes("lib-foot"));
  const p = page();
  await p.lex("loadLibrary")();
  assert.strictEqual(foot(p.body).length, 1);
  assert.strictEqual(foot(p.body)[0].tag, "p");
  assert.strictEqual(foot(p.body)[0].textContent, "Your own Claude setup on this machine also reaches boxes of the default agent account: 18 skills, 3 MCP servers.");
  assert.strictEqual(p.body.children[p.body.children.length - 1], foot(p.body)[0], "after both sections");

  const one = page({ api: async () => ({ entries: ENTRIES, host: { skills: 1, mcp: 1 } }) });
  await one.lex("loadLibrary")();
  assert.strictEqual(foot(one.body)[0].textContent, "Your own Claude setup on this machine also reaches boxes of the default agent account: 1 skill, 1 MCP server.");
  const zero = page({ api: async () => ({ entries: ENTRIES, host: { skills: 0, mcp: 2 } }) });
  await zero.lex("loadLibrary")();
  assert.match(foot(zero.body)[0].textContent, /: 0 skills, 2 MCP servers\.$/);

  for (const view of [{ entries: ENTRIES }, { entries: ENTRIES, host: null }]) {
    const none = page({ api: async () => view });
    await none.lex("loadLibrary")();
    assert.strictEqual(foot(none.body).length, 0, "no host, no line");
    assert.strictEqual(none.body.children.length, 2, "just the two sections");
  }
});

test("an empty library draws both sections with a zero count and no rows", async () => {
  for (const view of [{ entries: [] }, {}, null]) {
    const p = page({ api: async () => view });
    await p.lex("loadLibrary")();
    assert.deepStrictEqual(p.body.children.map((s) => s.children[0].children[1].textContent), ["0", "0"]);
    assert.strictEqual(p.body.querySelectorAll("tbody.crow").length, 0);
  }
});

test("loadLibrary: the pending line is asked for and always cleared; a failed fetch says why and keeps what was drawn", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(p.box.pending.map((r) => [r.container === p.body, r.text, r.done]), [[true, "Loading the library…", 1]]);
  assert.strictEqual(p.err.textContent, "");
  const drawn = p.body.children.slice();
  p.box.api = async () => { throw new Error("boom"); };
  await p.lex("loadLibrary")();
  assert.strictEqual(p.err.textContent, "Could not load the library: boom");
  assert.deepStrictEqual(p.body.children, drawn, "the last good page stays");
  assert.deepStrictEqual(p.box.pending.map((r) => r.done), [1, 1], "the pending line is cleared on the error exit too");
  // The next good load clears the message.
  p.box.api = async () => VIEW;
  await p.lex("loadLibrary")();
  assert.strictEqual(p.err.textContent, "");
});

test("loadLibrary: a slow earlier answer never paints over a later one", async () => {
  const p = page();
  let release;
  const slow = new Promise((r) => { release = r; });
  p.box.api = (path) => (p.box.apiCalls.push(path), p.box.apiCalls.length === 1 ? slow : Promise.resolve({ entries: [ENTRIES[5]], host: null }));
  const first = p.lex("loadLibrary")();
  await tick();
  await p.lex("loadLibrary")();
  assert.strictEqual(p.body.children[1].children[0].children[1].textContent, "1", "the later load painted");
  release(VIEW);
  await first;
  assert.strictEqual(p.body.children[1].children[0].children[1].textContent, "1", "the earlier one did not repaint");
  assert.strictEqual(p.body.children[0].children[0].children[1].textContent, "0");
});

test("a repaint replaces the page, it does not append to it", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  await p.lex("loadLibrary")();
  assert.strictEqual(p.body.children.length, 3);
  assert.strictEqual(p.body.querySelectorAll("tbody.crow").length, 8);
});

// ---- the page's markup, head, loader hook, icon and CSS ------------------------------------------------------------------------------

test("index.html: the Library tab is between #pf-navlist and Credentials with the book-open glyph; its panel follows #creds", () => {
  const nav = HTML.slice(HTML.indexOf('id="settings-tabs"'), HTML.indexOf('<div class="dbd split" id="manage"'));
  const at = (s) => { const i = nav.indexOf(s); assert.ok(i >= 0, s); return i; };
  assert.ok(at('id="pf-navlist"') < at('data-tab="library"') && at('data-tab="library"') < at('data-tab="creds"'));
  const m = /<button type="button" class="t" data-tab="library" role="tab" aria-selected="false" aria-controls="library"><svg data-uicon="book-open" width="15" height="15" aria-hidden="true"><\/svg>Library<\/button>/.exec(nav);
  assert.ok(m, "the tab button: glyph book-open at 15, then the word Library");
  assert.ok(/<div class="dbd pad" id="creds"[\s\S]*?<\/div>\s*<div class="dbd pad" id="library" role="tabpanel" hidden>\s*<div class="set-head"><\/div>\s*<div id="library-body"><\/div>\s*<div class="dlg-err" id="library-err"><\/div>\s*<\/div>/.test(HTML), "#library is a tabpanel right after #creds");
  const scripts = [...HTML.matchAll(/<script src="\/([\w-]+\.js)"/g)].map((x) => x[1]);
  assert.ok(scripts.includes("librarypage.js"));
  assert.ok(scripts.indexOf("librarypage.js") > scripts.indexOf("credentials.js"), "after credentials.js");
  assert.strictEqual(scripts.filter((s) => s === "librarypage.js").length, 1);
});

test("settingsHeadSpec('library') is the design's copy, and its action runs libpAddStart", () => {
  const { settingsHeadSpec } = require("../static/settingshead.js");
  assert.deepStrictEqual(settingsHeadSpec("library", {}), {
    title: "Library",
    desc: "MCP servers and skills an agent can use in a box. Each project turns on the ones it needs.",
    action: { id: "set-act-library", label: "Add from somewhere else…" },
  });
  let started = 0;
  const ctx = vm.createContext({ document: {}, libpAddStart: () => { started++; } });
  new vm.Script(read("settingshead.js"), { filename: "settingshead.js" }).runInContext(ctx);
  vm.runInContext('SETTINGS_HEAD_RUN["set-act-library"]()', ctx);
  assert.strictEqual(started, 1);
});

// fnSrc: one function's source out of a script.
function fnSrc(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

test("selectSettingsTab('library') calls loadLibrary, and no other tab does", () => {
  const calls = [];
  const el = () => ({ classList: { toggle() {} }, setAttribute() {}, dataset: {}, style: {} });
  const ctx = vm.createContext({
    document: { querySelectorAll: () => [], getElementById: el },
    setDialogError() {}, paintSettingsHead() {},
    loadLibrary: () => calls.push("library"), loadCredentials: () => calls.push("creds"),
  });
  new vm.Script(fnSrc(read("shell.js"), "selectSettingsTab"), { filename: "shell.js#selectSettingsTab" }).runInContext(ctx);
  vm.runInContext('selectSettingsTab("library")', ctx);
  assert.deepStrictEqual(calls, ["library"]);
  vm.runInContext('selectSettingsTab("creds")', ctx);
  assert.deepStrictEqual(calls, ["library", "creds"]);
  vm.runInContext('selectSettingsTab("about")', ctx);
  assert.deepStrictEqual(calls, ["library", "creds"]);
});

test("iconmap.js maps the library tab to book-open", () => {
  assert.strictEqual(require("../static/iconmap.js").ICON_SETTINGS_TAB.library, "book-open");
});

// parseRules: the rules of a stylesheet with comments off, as {selectors, body}; a selector list splits at the commas before the next
// "#page-host" or at the top level.
function parseRules(css) {
  const clean = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(clean))) {
    const sels = [];
    let depth = 0, cur = "";
    for (const ch of m[1]) {
      if (ch === "(" || ch === "[") depth++;
      if (ch === ")" || ch === "]") depth--;
      if (ch === "," && depth === 0) { sels.push(cur.trim()); cur = ""; } else cur += ch;
    }
    sels.push(cur.trim());
    out.push({ selectors: sels, body: m[2].replace(/\s+/g, " ").trim() });
  }
  return out;
}
const decls = (css, sel) => {
  const out = new Map();
  for (const r of parseRules(css)) if (r.selectors.includes(sel)) for (const d of r.body.split(";")) { const i = d.indexOf(":"); if (i > 0) out.set(d.slice(0, i).trim(), d.slice(i + 1).trim()); }
  return out;
};

const P = "#page-host > #settings-modal.as-page";
const DESK = read("desktop.css");

test("desktop.css: Library sits second in the nav, after the project list and before Agent accounts", () => {
  assert.strictEqual(decls(DESK, P + ' > #settings-tabs .t[data-tab="library"]').get("order"), "2");
});

test("desktop.css: every table-skin rule of Credentials that the Library's DOM uses names #library too, with the same declarations", () => {
  const D = P + " :is(#creds, #cred-drawer) ";
  const used = [
    ".ctab-sec", ".sec-h", ".ctab-sec > .sec-h", ".ctab-sec > .sec-h > h2", ".sec-h .ui-icon", ".ctab td", ".ctab th:first-child", ".ctab td:first-child",
    ".ctab th:last-child", ".ctab td:last-child", ".ctab tbody.crow td", ".ctab .c-main", ".ctab .c-nm",
    '.ctab-sec:not([data-group="aws"]) .ctab', '.ctab-sec:not([data-group="aws"]) .ctab th', ".ctab tbody.crow + tbody.crow > tr:first-child > td",
    ".ctab .c-main.mono", ".ctab .c-sub", ".ctab .c-sub.mono", ".ctab .c-main > * + .chip", ".ctab .c-main .chip", ".ctab .ctab-act", ".ctab .ent-act",
  ];
  const rules = parseRules(DESK);
  for (const suffix of used) {
    const r = rules.find((x) => x.selectors.includes(D + suffix));
    assert.ok(r, "the Credentials rule for " + suffix);
    assert.ok(r.selectors.includes(P + " #library " + suffix), "#library is in the selector list of " + suffix);
    // Same specificity as the Credentials selector: one id (#library) in place of the :is() (an id), nothing added.
    assert.ok(r.selectors.length >= 2);
  }
  // Credentials' own widths are not borrowed: the Library has its own.
  for (const n of [1, 2, 3, 4, 5]) {
    const r = rules.find((x) => x.selectors.includes(D + '.ctab-sec:not([data-group="aws"]) .ctab col:nth-child(' + n + ")"));
    assert.ok(r && !r.selectors.some((s) => s.includes("#library")), "Credentials' column " + n + " share is its own");
  }
});

test("desktop.css: Library columns 30 / 15.5 / 12.5 / 22 / 20 %, From and Version never wrap, the chip's 6px, the muted foot line", () => {
  const L = P + " #library";
  assert.deepStrictEqual([1, 2, 3, 4, 5].map((n) => decls(DESK, L + " .ctab col:nth-child(" + n + ")").get("width")), ["30%", "15.5%", "12.5%", "22%", "20%"]);
  assert.strictEqual(decls(DESK, L + " .ctab td:nth-child(2)").get("white-space"), "nowrap");
  assert.strictEqual(decls(DESK, L + " .ctab td:nth-child(3)").get("white-space"), "nowrap");
  const chip = decls(DESK, L + " .ctab .c-sub .chip");
  assert.strictEqual(chip.get("margin-left"), "6px");
  assert.strictEqual(chip.get("font-family"), "var(--font-ui)");
  const foot = decls(DESK, L + " .lib-foot");
  assert.strictEqual(foot.get("color"), "var(--muted)");
  assert.strictEqual(foot.get("font-size"), "var(--t-sm)");
  // The body is a column (app.css gives that to #creds-body only); a card is a flex column; the buttons' group is a flex row.
  assert.strictEqual(decls(DESK, L + "-body").get("display"), "flex");
  assert.strictEqual(decls(DESK, L + "-body").get("flex-direction"), "column");
  assert.strictEqual(decls(DESK, L + " .sec").get("flex-direction"), "column");
  assert.strictEqual(decls(DESK, L + " .ent-act").get("display"), "flex");
  // All of it inside the one desktop media block.
  const open = DESK.indexOf("@media (min-width: 701px)");
  assert.strictEqual((DESK.match(/@media \(min-width: 701px\)/g) || []).length, 1);
  assert.ok(open >= 0 && DESK.indexOf(L + " .lib-foot") > open);
});

test("phone.css hides the Library tab button inside its one phone media block", () => {
  const css = read("phone.css");
  assert.strictEqual((css.match(/^@media/gm) || []).length, 1);
  assert.strictEqual(decls(css, '#settings-tabs .t[data-tab="library"]').get("display"), "none");
  const at = css.indexOf('#settings-tabs .t[data-tab="library"]');
  assert.ok(at > css.indexOf("@media (max-width: 700px)"));
});

test("the page keeps no hand-written word of a model cell: it draws what libRowsFor says (a changed model changes the page)", async () => {
  const p = page();
  // Replace the model's rows: the page must show them, not its own idea of the cells.
  p.box.libRowsFor = (entries, kind) => [{ name: kind + "-x", sub: "", subMono: false, chip: "", from: "F", version: "V", versionMono: true, versionMuted: false, on: "O", onMuted: true, actions: ["remove"] }];
  await p.lex("loadLibrary")();
  const rows = p.body.querySelectorAll("tbody.crow").map((tb) => tb.children[0].children.slice(0, 4).map((td) => td.textContent));
  assert.deepStrictEqual(rows, [["mcp-x", "F", "V", "O"], ["skill-x", "F", "V", "O"]]);
});
