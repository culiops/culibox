"use strict";
// librarypage.js: Settings > Library against the fake DOM, and the pieces around it (index.html's tab and panel, the head's
// copy, shell.js calling the loader, desktop.css's Library rules, phone.css hiding the tab). The page's scripts run in a vm context
// with NO require: the way the browser runs them (the model's bare-name reads of accessmodel.js must resolve there).
// The DOM must show the fixture's cells.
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
  // The ask dialog (shell.js askDialog) as far as the Library's flows touch it: #ask-modal (open, close), #ask-input inside
  // #ask-extra's sibling box, #ask-ok, and the page head's Add button. Each askDialog call is recorded in box.asks with the
  // promise's resolver; a test answers it with answer(ask, outcome, value).
  const modal = doc.createElement("dialog");
  modal.id = "ask-modal"; modal.open = false; byId["ask-modal"] = modal;
  const askBody = doc.createElement("div");
  const askExtra = doc.createElement("div"); askExtra.id = "ask-extra"; askBody.appendChild(askExtra); byId["ask-extra"] = askExtra;
  const askInput = doc.createElement("input"); askInput.id = "ask-input"; askBody.appendChild(askInput); byId["ask-input"] = askInput;
  const askOk = doc.createElement("button"); askOk.id = "ask-ok"; byId["ask-ok"] = askOk;
  const addBtn = doc.createElement("button"); addBtn.id = "set-act-library"; addBtn.textContent = "Add from somewhere else…"; byId["set-act-library"] = addBtn;
  doc.getElementById = (id) => byId[id] || null;
  let current = null;
  modal.close = (v) => { if (current) { const c = current; current = null; modal.open = false; c.resolve({ outcome: v === "confirm" ? "confirm" : "cancel", value: askInput.value }); } };
  const box = Object.assign({
    asks: [], fetches: [], pendings: [],
    askDialog: (opts) => new Promise((resolve) => {
      askInput.value = opts.input ? (opts.value || "") : ""; askInput.oninput = null; askOk.disabled = false; askOk.textContent = opts.confirmLabel || "OK";
      modal.open = true;
      askExtra.scrollTop = 760; askBody.scrollTop = 760; // what focusing Cancel does to a long card
      const a = { opts, resolve: (v) => { modal.open = false; resolve(v); }, input: askInput, ok: askOk };
      current = a; box.asks.push(a);
    }),
    withPending: (el, label, fn) => { box.pendings.push({ el, label }); return fn(); },
    fetch: async (url, init) => { box.fetches.push([url, init]); return { ok: true, status: 200, text: async () => "file text of " + url, json: async () => ({}) }; },
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON,
    apiCalls: [], pending: [],
    api: async (p) => { box.apiCalls.push(p); return VIEW; },
    pendingRegion: (container, text) => { const rec = { container, text, done: 0 }; box.pending.push(rec); return () => { rec.done++; }; },
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["kitmenu.js", "accessmodel.js", "libraryupdates.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, byId, modal, askExtra, askBody, body: byId["library-body"], err: byId["library-err"], lex: (name) => vm.runInContext(name, ctx) };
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

// Library slice 2 Part B (R15): the foot line that counted the machine's own skills and MCP servers is gone (boxes get none of them now). A
// `host` member from an older server draws nothing.
test("no foot line: a host member in the answer draws nothing after the sections", async () => {
  for (const view of [VIEW, { entries: ENTRIES }, { entries: ENTRIES, host: { skills: 1, mcp: 1 } }]) {
    const p = page({ api: async () => view });
    await p.lex("loadLibrary")();
    // MCP, Skills, Tools, then one line for the empty Plugins and Program folders (UI simplify slice E).
    assert.strictEqual(p.body.children.length, 4, "just the sections: " + JSON.stringify(view.host));
    assert.strictEqual(p.body.children.filter((n) => classes(n).includes("lib-foot")).length, 0);
  }
  assert.strictEqual(page().lex("typeof libpHostLine"), "undefined", "the function is gone");
});

// UI simplify slice E: the empty Skills, Plugins and Program folders are one line, not three empty tables.
test("an empty library draws MCP servers and Tools with a zero count, one line for the other three, and no rows", async () => {
  for (const view of [{ entries: [] }, {}, null]) {
    const p = page({ api: async () => view });
    await p.lex("loadLibrary")();
    assert.deepStrictEqual(p.body.children.map((s) => s.getAttribute("data-group")), ["mcp", "tools", "none"]);
    assert.deepStrictEqual(p.body.children.slice(0, 2).map((s) => s.children[0].children[1].textContent), ["0", "0"]);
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
  assert.strictEqual(p.body.children.length, 4, "the three tables and the empty kinds' line (no foot line since R15)");
  assert.strictEqual(p.body.querySelectorAll("tbody.crow").length, 8);
});

// ---- the page's markup, head, loader hook, icon and CSS ------------------------------------------------------------------------------

test("index.html: the Library tab is between #pf-navlist and Credentials with the book-open glyph; its panel follows #creds", () => {
  const nav = HTML.slice(HTML.indexOf('id="settings-tabs"'), HTML.indexOf('<div class="dbd split" id="manage"'));
  const at = (s) => { const i = nav.indexOf(s); assert.ok(i >= 0, s); return i; };
  assert.ok(at('id="pf-navlist"') < at('data-tab="library"') && at('data-tab="library"') < at('data-tab="creds"'));
  const m = /<button type="button" class="t" data-tab="library" role="tab" aria-selected="false" aria-controls="library"><svg data-uicon="book-open" width="15" height="15" aria-hidden="true"><\/svg>Library<span class="chip tnum lib-tab-count" id="lib-tab-count" role="img" hidden><\/span><\/button>/.exec(nav);
  assert.ok(m, "the tab button: glyph book-open at 15, the word Library, then the hidden count chip (1c)");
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
    desc: "MCP servers, skills, plugins and programs for your agent. Each project turns on the ones it needs. On Host, only skills load.",
    action: { id: "set-act-library", label: "Add" }, // one Add (UI simplify slice E)
    more: [], // "from this machine" is in its menu, where the server wires it (library-host.test.js)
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

test("desktop.css: every table-skin rule of Credentials that the Library's DOM uses has #library in its selector list", () => {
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
    // The list holds the Credentials selector and the #library one at least.
    assert.ok(r.selectors.length >= 2);
  }
  // Credentials' own widths are not borrowed: the Library has its own.
  for (const n of [1, 2, 3, 4, 5]) {
    const r = rules.find((x) => x.selectors.includes(D + '.ctab-sec:not([data-group="aws"]) .ctab col:nth-child(' + n + ")"));
    assert.ok(r && !r.selectors.some((s) => s.includes("#library")), "Credentials' column " + n + " share is its own");
  }
});

test("desktop.css: Library columns 30 / 15.5 / 12.5 / 22 / 20 %, From and Version never wrap, the chip's 6px, no foot line rule", () => {
  const L = P + " #library";
  assert.deepStrictEqual([1, 2, 3, 4, 5].map((n) => decls(DESK, L + " .ctab col:nth-child(" + n + ")").get("width")), ["30%", "15.5%", "12.5%", "22%", "20%"]);
  assert.strictEqual(decls(DESK, L + " .ctab td:nth-child(2)").get("white-space"), "nowrap");
  assert.strictEqual(decls(DESK, L + " .ctab td:nth-child(3)").get("white-space"), "nowrap");
  const chip = decls(DESK, L + " .ctab .c-sub .chip");
  assert.strictEqual(chip.get("margin-left"), "6px");
  assert.strictEqual(chip.get("font-family"), "var(--font-ui)");
  assert.ok(!DESK.includes(" .lib-foot"), "R15: the foot line and its rule are gone");
  // The body is a column (app.css gives that to #creds-body only); a card is a flex column; the buttons' group is a flex row.
  assert.strictEqual(decls(DESK, L + "-body").get("display"), "flex");
  assert.strictEqual(decls(DESK, L + "-body").get("flex-direction"), "column");
  assert.strictEqual(decls(DESK, L + " .sec").get("flex-direction"), "column");
  assert.strictEqual(decls(DESK, L + " .ent-act").get("display"), "flex");
  // All of it inside the one desktop media block.
  const open = DESK.indexOf("@media (min-width: 701px)");
  assert.strictEqual((DESK.match(/@media \(min-width: 701px\)/g) || []).length, 1);
  assert.ok(open >= 0 && DESK.indexOf(L + " .ent-act") > open);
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
  p.box.libRowsFor = (entries, kind) => kind === "app" || kind === "folder" || kind === "tool" ? [] : [{ name: kind + "-x", sub: "", subMono: false, chip: "", from: "F", version: "V", versionMono: true, versionMuted: false, on: "O", onMuted: true, actions: ["remove"] }];
  await p.lex("loadLibrary")();
  const rows = p.body.querySelectorAll("tbody.crow").map((tb) => tb.children[0].children.slice(0, 4).map((td) => td.textContent));
  assert.deepStrictEqual(rows, [["mcp-x", "F", "V", "O"], ["skill-x", "F", "V", "O"], ["plugin-x", "F", "V", "O"]]);
});

// Task A4: the catalog's apps are a fourth, read-only table, drawn only when the Library lists one: no View, no Remove, and the row's action is
// the words that say where an app is turned on.
test("an app of the catalog is a read-only row in an Apps table, drawn only when there is one", async () => {
  const app = { name: "weekly", kind: "app", origin: "shipped", description: "A weekly report", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  const none = page();
  await none.lex("loadLibrary")();
  assert.deepStrictEqual(none.body.querySelectorAll("section.sec").map((s) => s.getAttribute("data-group")), ["mcp", "skills", "tools", "none"]);
  const p = page({ api: async () => ({ entries: [app] }) });
  await p.lex("loadLibrary")();
  const secs = p.body.querySelectorAll("section.sec");
  assert.deepStrictEqual(secs.map((s) => s.getAttribute("data-group")), ["mcp", "tools", "apps", "none"]);
  const rows = secs[2].querySelectorAll("tbody.crow");
  assert.strictEqual(rows.length, 1);
  assert.ok(rows[0].textContent.includes("weekly") && rows[0].textContent.includes("Turn on from the project's Apps block"));
});

// Task F2: the app row's words are the way to the Apps block (pfv-apps.js pfappOpenFromLibrary), with the entry it is on in; its On cell
// is where the app is on, which the server reads from the app instances (an app is never a pick).
test("an app row's action is a link to the project's Apps block; no View, no Remove", async () => {
  const app = { name: "weekly", kind: "app", origin: "shipped", description: "A weekly report", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: ["infra-prod"] };
  const opened = [];
  const p = page({ api: async () => ({ entries: [app] }), pfappOpenFromLibrary: (e) => { opened.push(e.name + ":" + e.on_in.join(",")); return Promise.resolve("opened"); } });
  await p.lex("loadLibrary")();
  const row = p.body.querySelector('section[data-group="apps"]').querySelectorAll("tbody.crow")[0];
  const btns = row.querySelectorAll("button");
  assert.strictEqual(btns.length, 1, "the link only: no View, no Remove");
  assert.strictEqual(btns[0].textContent, "Turn on from the project's Apps block");
  assert.strictEqual(btns[0].className, "link");
  assert.strictEqual(btns[0].type, "button");
  assert.ok(row.textContent.includes("infra-prod"), "the On cell names the project the app is on");
  btns[0].click();
  assert.deepStrictEqual(opened, ["weekly:infra-prod"]);
});

// Apps phase 1 (F3): when no project fits the app, its row also offers "Create a project for this app" (pfv-appsenable.js decides, from the
// catalog, which the Library reads before it draws an app row).
test("an app row gets F3's Create a project for this app after its link, once the catalog is read", async () => {
  const app = { name: "weekly", kind: "app", origin: "shipped", description: "A weekly report", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  const order = [];
  let catalog = null;
  const p = page({
    api: async () => { order.push("library"); return { entries: [app] }; },
    pfappLoadCatalog: async (force) => { order.push("catalog" + (force === true ? ":fresh" : "")); catalog = [{ app: "weekly" }]; },
    pfappenLibraryOffer: (e) => {
      order.push("offer:" + e.name + ":" + (catalog ? "read" : "unread"));
      const b = p.doc.createElement("button");
      b.className = "link";
      b.textContent = "Create a project for this app";
      return b;
    },
  });
  await p.lex("loadLibrary")();
  assert.deepStrictEqual(order, ["library", "catalog:fresh", "offer:weekly:read"], "read fresh each time: which projects fit moves with them");
  const row = p.body.querySelector('section[data-group="apps"]').querySelectorAll("tbody.crow")[0];
  assert.deepStrictEqual(row.querySelectorAll("button").map((b) => b.textContent), ["Turn on from the project's Apps block", "Create a project for this app"]);
  // With no app in the Library, the catalog is not asked for.
  const q = page({ api: async () => ({ entries: [] }), pfappLoadCatalog: async () => { throw new Error("not asked"); } });
  await q.lex("loadLibrary")();
});

// F7 visual check: an app row holds up to five links ("Turn on from...", three "Turn on in <project>", "and N more"). In the 20% nowrap actions
// cell they ran out of it over the name column; an app row's actions stack and wrap instead.
test("an app row's actions are a stacking group that may wrap; the desktop CSS gives that group a column", async () => {
  const app = { name: "weekly", kind: "app", origin: "shipped", description: "A weekly report", source: { type: "builtin" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  const mcp = { name: "grafana", kind: "mcp", origin: "shipped", description: "Dashboards", source: { type: "image" }, version: { label: "1.0.0" }, scripts: 0, extra: [], on_in: [] };
  const p = page({ api: async () => ({ entries: [app, mcp] }), pfappLoadCatalog: async () => {} });
  await p.lex("loadLibrary")();
  const act = (g) => p.body.querySelector('section[data-group="' + g + '"]').querySelectorAll("tbody.crow")[0].querySelectorAll(".ent-act")[0];
  assert.ok(String(act("apps").className).split(" ").includes("lib-act-app"), "the app row's group is marked");
  assert.ok(!String(act("mcp").className).split(" ").includes("lib-act-app"), "an MCP row's is not");
  const L = P + " #library";
  const g = decls(DESK, L + " .ctab .ent-act.lib-act-app");
  assert.strictEqual(g.get("flex-direction"), "column");
  assert.strictEqual(g.get("align-items"), "flex-end");
  assert.strictEqual(g.get("white-space"), "normal");
  const fits = decls(DESK, L + " .ctab .ent-act.lib-act-app .appen-fits");
  assert.strictEqual(fits.get("display"), "flex");
  assert.strictEqual(fits.get("flex-direction"), "column");
  assert.strictEqual(fits.get("align-items"), "flex-end");
  const link = decls(DESK, L + " .ctab .ent-act.lib-act-app .link");
  assert.strictEqual(link.get("white-space"), "normal");
  assert.strictEqual(link.get("text-align"), "right");
  assert.ok(DESK.indexOf(L + " .ctab .ent-act.lib-act-app") > DESK.indexOf("@media (min-width: 701px)"), "inside the desktop block");
});


// ---------------------------------------------------------------------------------------------------------------------------
// The add, view and remove dialogs.

const CHECK_SKILL = {
  check: "c1", kind: "skill", where: "github.com/example-org/agent-skills · skills/incident-notes · a1b2c3d", commit: "a1b2c3d4e5f6",
  skills: [{ name: "incident-notes", path: "skills/incident-notes", files: 2, lines: 84, instructions: ["SKILL.md"], scripts: ["scripts/collect.sh"], extra: [], taken: false }],
};
const CHECK_MCP = { check: "c2", kind: "mcp", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com", name: "example-kb" };
const CHECK_MANY = {
  check: "c3", kind: "skill", where: "github.com/example-org/agent-skills · a1b2c3d",
  skills: [
    { name: "incident-notes", path: "skills/incident-notes", files: 2, lines: 84, instructions: ["SKILL.md"], scripts: ["scripts/collect.sh"], extra: [], taken: false },
    { name: "terraform-review", path: "skills/tf-review-folder", files: 1, lines: 30, instructions: ["SKILL.md", "CHECKS.md"], scripts: [], extra: ["allowed-tools"], taken: false },
    { name: "pre-flight", path: "skills/pre-flight", files: 1, lines: 12, instructions: ["SKILL.md"], scripts: [], extra: [], taken: true },
  ],
};

// A page whose api records [path, method, body] and answers like the server: check -> the given answer (or throws it), add -> 201,
// delete -> 204, the list -> VIEW.
function libApi(answers) {
  const calls = [];
  const api = async (p, o) => {
    const method = (o && o.method) || "GET";
    calls.push([p, method, o && o.body ? JSON.parse(o.body) : undefined]);
    const a = answers && answers[method + " " + p];
    if (a instanceof Error) throw a;
    if (a !== undefined) return a;
    if (p === "/api/library/add") return { added: [] };
    if (method === "DELETE") return null;
    return VIEW;
  };
  return { api, calls };
}
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status: status || 400 });
// answer: resolve the ask a flow is waiting on.
function answer(ask, outcome, value) {
  if (value !== undefined) ask.input.value = value;
  ask.ok.disabled = false;
  ask.resolve({ outcome, value: ask.input.value });
}
// Objects made inside the page's vm context are not of this realm: compare their JSON.
const plain = (v) => JSON.parse(JSON.stringify(v));
const last = (p) => p.box.asks[p.box.asks.length - 1];
// Wait until n asks were made (the flow runs on promises).
async function asks(p, n) { for (let i = 0; i < 20 && p.box.asks.length < n; i++) await tick(); assert.strictEqual(p.box.asks.length, n); return last(p); }
const kvsRows = (kvs) => {
  const out = [];
  for (let i = 0; i < kvs.children.length; i += 2) {
    const v = kvs.children[i + 1];
    out.push({ label: kvs.children[i].textContent, value: ownText(v), warn: classes(v).includes("lib-warn"), view: v.querySelector("button.link") });
  }
  return out;
};

test("step 1 asks for the address as D2a: the real askDialog options, the help line under the input, gone when it closes", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  const ask = await asks(p, 1);
  assert.deepStrictEqual(plain(ask.opts), {
    title: "Add from somewhere else", input: true, label: "Where is it?", placeholder: "https://github.com/owner/repo, https://mcp.example.com/mcp or https://example.com/tool.tar.gz",
    confirmLabel: "Check", cancelLabel: "Cancel", wide: true,
  });
  const parent = ask.input.parent;
  const help = parent.children[parent.children.indexOf(ask.input) + 1];
  assert.strictEqual(help.tag, "p");
  assert.strictEqual(help.className, "lib-help");
  assert.strictEqual(help.textContent, "A git repository that holds skills or Claude Code plugins, the address of an MCP server, or a download of a program for Linux. Or the full path of a folder on this machine that holds your own programs.");
  answer(ask, "cancel");
  await flow;
  assert.strictEqual(parent.children.includes(help), false, "the help line leaves with the dialog");
  assert.deepStrictEqual(L.calls, [], "Cancel asks the server nothing");
});

test("step 1: Check is off while the address is empty; Cancel and an empty answer never reach the server", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.ok.disabled, true, "nothing typed yet");
  ask.input.value = "  ";
  ask.input.oninput();
  assert.strictEqual(ask.ok.disabled, true);
  ask.input.value = "https://github.com/o/r";
  ask.input.oninput();
  assert.strictEqual(ask.ok.disabled, false);
  answer(ask, "cancel");
  await flow;
  assert.deepStrictEqual(L.calls, []);
});

test("Check posts the trimmed address to /api/library/check behind withPending with the Checking… line, on the page's Add button", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_MCP });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "  https://mcp.example-kb.com/mcp  ");
  await asks(p, 2);
  assert.deepStrictEqual(L.calls, [["/api/library/check", "POST", { address: "https://mcp.example-kb.com/mcp" }]]);
  assert.deepStrictEqual(p.box.pendings.map((x) => [x.el === p.byId["set-act-library"], x.label]), [[true, "Checking…"]]);
  answer(last(p), "cancel");
  await flow;
});

test("a refusal reopens step 1 with the typed address and the server's words in place of the help line (lib-help err)", async () => {
  const L = libApi({ "POST /api/library/check": refusal("No skill was found at this address. A skill is a folder with a SKILL.md file.", "no_skill") });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/empty");
  const again = await asks(p, 2);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  assert.strictEqual(again.opts.value, "https://github.com/o/empty", "the typed address is back in the field");
  const kids = again.input.parent.children;
  const help = kids[kids.indexOf(again.input) + 1];
  assert.strictEqual(help.className, "lib-help err");
  assert.strictEqual(help.textContent, "No skill was found at this address. A skill is a folder with a SKILL.md file.");
  assert.strictEqual(kids.filter((n) => classes(n).includes("lib-help")).length, 1, "the error replaces the help line, it does not stack");
  answer(again, "cancel");
  await flow;
});

test("a busy check (429, code busy) reopens step 1 with the server's words in the same place as any other refusal", async () => {
  const busy = "CuliBox is already checking other addresses. Try again in a minute.";
  // The real api/apiRun of app.js, over a fake fetch that answers like the server: 429 and {error, code:"busy"}.
  const wire = [];
  const p = page({
    api: undefined,
    fetch: async (url, init) => {
      wire.push([url, init && init.method]);
      return { ok: false, status: 429, statusText: "Too Many Requests", headers: { get: () => null }, json: async () => ({ error: busy, code: "busy" }) };
    },
  });
  const appSrc = read("app.js");
  for (const n of ["api", "apiRun"]) new vm.Script(fnSrc(appSrc, n), { filename: "app.js#" + n }).runInContext(p.box);
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const again = await asks(p, 2);
  assert.deepStrictEqual(wire, [["/api/library/check", "POST"]]);
  assert.strictEqual(again.opts.value, "https://github.com/o/r", "the typed address is back in the field");
  const kids = again.input.parent.children;
  const help = kids[kids.indexOf(again.input) + 1];
  assert.strictEqual(help.className, "lib-help err");
  assert.strictEqual(help.textContent, busy);
  answer(again, "cancel");
  await flow;
});

test("step 2 for one skill is D2b: title, where line, the rows without Websites and Token, the note, Cancel focused", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_SKILL });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/example-org/agent-skills/tree/main/skills/incident-notes");
  const ask = await asks(p, 2);
  const o = ask.opts;
  assert.strictEqual(o.title, "Add incident-notes to the library?");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.focusCancel, true);
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.confirmLabel, "Add to library");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.input, undefined, "a skill has no name field");
  assert.deepStrictEqual(plain(o.notes), [["CuliBox keeps this exact version until you choose an update. It starts turned off in every project."]]);
  const [where, kvs] = o.extra;
  assert.strictEqual(where.tag, "p");
  assert.strictEqual(where.className, "lib-where");
  assert.strictEqual(where.textContent, "github.com/example-org/agent-skills · skills/incident-notes · a1b2c3d");
  assert.strictEqual(kvs.className, "ac-kvs lib-kvs");
  const rows = kvsRows(kvs);
  assert.deepStrictEqual(rows.map((r) => [r.label, r.value, r.warn, !!r.view]), [
    ["Kind", "Skill", false, false],
    ["Updates", "None: this address names one fixed version", false, false],
    ["Instructions", "1 file, 84 lines", false, true],
    ["Scripts", "1 script the agent can run: scripts/collect.sh", true, true],
  ]);
  assert.strictEqual(rows[2].view.textContent, "View");
  assert.strictEqual(rows[2].view.type, "button");
  assert.deepStrictEqual(kvs.children[0].className, "t-sm muted");
  assert.deepStrictEqual(kvs.children[1].className, "t-md");
  assert.strictEqual(kvs.children[7].className, "t-md lib-warn");
  answer(ask, "cancel");
  await flow;
  assert.strictEqual(L.calls.length, 1, "Cancel adds nothing");
});

test("step 2 words per count: plural files and scripts, Scripts none (not amber, no View), Extra settings only when present", async () => {
  const sk = { name: "x", path: "skills/x", files: 5, lines: 9, instructions: ["SKILL.md", "B.md"], scripts: ["a.sh", "b.py"], extra: ["allowed-tools", "hooks"], taken: false };
  const none = { name: "y", path: "y", files: 1, lines: 3, instructions: ["SKILL.md"], scripts: [], extra: [], taken: false };
  for (const [skill, want] of [
    [sk, [["Kind", "Skill", false, false], ["Updates", "None: this address names one fixed version", false, false], ["Instructions", "2 files, 9 lines", false, true], ["Scripts", "2 scripts the agent can run: a.sh, b.py", true, true], ["Extra settings", "allowed-tools, hooks", true, true]]],
    [none, [["Kind", "Skill", false, false], ["Updates", "None: this address names one fixed version", false, false], ["Instructions", "1 file, 3 lines", false, true], ["Scripts", "none", false, false]]],
  ]) {
    const p = page({ api: libApi({ "POST /api/library/check": { check: "c", kind: "skill", where: "w", skills: [skill] } }).api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://github.com/o/r");
    const ask = await asks(p, 2);
    assert.deepStrictEqual(kvsRows(ask.opts.extra[1]).map((r) => [r.label, r.value, r.warn, !!r.view]), want);
    answer(ask, "cancel");
    await flow;
  }
});

test("Add to library posts the check id and the skill, then reloads the page's list", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_SKILL });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  answer(await asks(p, 2), "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.map((c) => c.slice(0, 2)), [["/api/library/check", "POST"], ["/api/library/add", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(L.calls[1][2], { check: "c1", skills: ["incident-notes"] });
  assert.strictEqual(p.body.children.length, 4, "the list was painted again");
});

test("several skills: title Add skills to the library?, a tick per skill (a taken one off and disabled with its line), Add N skills follows the ticks, only ticked names are sent", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_MANY });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const ask = await asks(p, 2);
  assert.strictEqual(ask.opts.title, "Add skills to the library?");
  assert.strictEqual(ask.opts.confirmLabel, "Add 2 skills");
  assert.strictEqual(ask.opts.focusCancel, true);
  assert.strictEqual(ask.opts.cls, "lib-check");
  const root = p.doc.createElement("div");
  for (const n of ask.opts.extra) root.appendChild(n);
  const labels = root.querySelectorAll("label.pfv-check");
  assert.strictEqual(labels.length, 3);
  const box = (l) => l.querySelector("input");
  assert.deepStrictEqual(labels.map((l) => [box(l).type, box(l).checked, box(l).disabled]), [["checkbox", true, false], ["checkbox", true, false], ["checkbox", false, true]]);
  assert.deepStrictEqual(labels.map((l) => l.querySelector("span.pfv-check-t").textContent), ["incident-notes", "terraform-review", "pre-flight"]);
  assert.match(root.textContent, /The library already has an entry named pre-flight\./);
  assert.doesNotMatch(root.textContent, /named incident-notes/);
  // Each skill's own rows follow its tick.
  const rows = root.querySelectorAll("div.lib-kvs").map(kvsRows);
  assert.deepStrictEqual(rows[0].map((r) => r.label), ["Kind", "Updates"]);
  assert.deepStrictEqual(rows.slice(1).map((r) => r.map((x) => x.label)), [["Instructions", "Scripts"], ["Instructions", "Scripts", "Extra settings"]]);
  // Unticking terraform-review: the button follows.
  box(labels[1]).checked = false;
  box(labels[1]).onchange();
  assert.strictEqual(ask.ok.textContent, "Add 1 skill");
  assert.strictEqual(ask.ok.disabled, false);
  box(labels[0]).checked = false;
  box(labels[0]).onchange();
  assert.strictEqual(ask.ok.disabled, true, "nothing ticked: nothing to add");
  box(labels[0]).checked = true;
  box(labels[0]).onchange();
  box(labels[1]).checked = true;
  box(labels[1]).onchange();
  assert.strictEqual(ask.ok.textContent, "Add 2 skills");
  box(labels[1]).checked = false;
  box(labels[1]).onchange();
  answer(ask, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.find((c) => c[0] === "/api/library/add")[2], { check: "c3", skills: ["incident-notes"] });
});

test("step 2 for an MCP server: the address, a Name field with the prefill, Kind, Websites and Token rows, the live-service note", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_MCP });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://mcp.example-kb.com/mcp");
  const ask = await asks(p, 2);
  const o = ask.opts;
  assert.strictEqual(o.title, "Add example-kb to the library?");
  assert.strictEqual(o.cls, "lib-check");
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.input, true);
  assert.strictEqual(o.label, "Name");
  assert.strictEqual(o.value, "example-kb");
  assert.strictEqual(o.confirmLabel, "Add to library");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.deepStrictEqual(plain(o.notes), [["This is a live service: its owner can change what it offers at any time. It starts turned off in every project."]]);
  assert.strictEqual(o.extra[0].className, "lib-where");
  assert.strictEqual(o.extra[0].textContent, "https://mcp.example-kb.com/mcp");
  assert.deepStrictEqual(kvsRows(o.extra[1]).map((r) => [r.label, r.value, r.warn, !!r.view]), [
    ["Kind", "MCP server", false, false], ["Websites", "mcp.example-kb.com", false, false], ["Token", "none needed", false, false],
  ]);
  answer(ask, "confirm", "docs-kb");
  await flow;
  assert.deepStrictEqual(L.calls.find((c) => c[0] === "/api/library/add")[2], { check: "c2", name: "docs-kb" });
});

test("an MCP name refusal reopens step 2 with the typed name and the server's words; a second try can succeed", async () => {
  let n = 0;
  const L = libApi();
  const inner = L.api;
  const api = async (path, o) => {
    if (path === "/api/library/check") return CHECK_MCP;
    if (path === "/api/library/add" && ++n === 1) { L.calls.push([path, "POST", JSON.parse(o.body)]); throw refusal("The library already has an entry named grafana.", "name_taken", 409); }
    return inner(path, o);
  };
  const p = page({ api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://mcp.example-kb.com/mcp");
  answer(await asks(p, 2), "confirm", "grafana");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add example-kb to the library?");
  assert.strictEqual(again.opts.value, "grafana", "the refused name stays in the field");
  const err = again.opts.extra.find((x) => classes(x).includes("lib-help"));
  assert.strictEqual(err.className, "lib-help err");
  assert.strictEqual(err.textContent, "The library already has an entry named grafana.");
  answer(again, "confirm", "kb-docs");
  await flow;
  assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2].name), ["grafana", "kb-docs"]);
});

test("R15: an MCP name the server calls bad_name reopens step 2 with the typed name and the server's words, like name_taken and name_reserved", async () => {
  for (const code of ["name_taken", "name_reserved", "bad_name"]) {
    let n = 0;
    const L = libApi();
    const inner = L.api;
    const words = code + " words from the server.";
    const api = async (path, o) => {
      if (path === "/api/library/check") return CHECK_MCP;
      if (path === "/api/library/add" && ++n === 1) { L.calls.push([path, "POST", JSON.parse(o.body)]); throw refusal(words, code, 409); }
      return inner(path, o);
    };
    const p = page({ api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://mcp.example-kb.com/mcp");
    answer(await asks(p, 2), "confirm", "Bad Name");
    const again = await asks(p, 3);
    assert.strictEqual(again.opts.title, "Add example-kb to the library?", code);
    assert.strictEqual(again.opts.value, "Bad Name", code + ": the refused name stays in the field");
    const err = again.opts.extra.find((x) => classes(x).includes("lib-help"));
    assert.strictEqual(err.className, "lib-help err", code);
    assert.strictEqual(err.textContent, words, code);
    answer(again, "confirm", "kb-docs");
    await flow;
    assert.deepStrictEqual(L.calls.filter((c) => c[0] === "/api/library/add").map((c) => c[2].name), ["Bad Name", "kb-docs"], code);
  }
});

test("an expired check sends the user back to step 1 with the server's words and the address", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_SKILL, "POST /api/library/add": refusal("This check has expired. Check the address again.", "check_expired", 410) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  answer(await asks(p, 2), "confirm");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  assert.strictEqual(again.opts.value, "https://github.com/o/r");
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, "This check has expired. Check the address again.");
  answer(again, "cancel");
  await flow;
});

test("a second Add from somewhere else while one is open does not open a second dialog", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpAddStart")();
  await asks(p, 1);
  await p.lex("libpAddStart")();
  assert.strictEqual(p.box.asks.length, 1);
  answer(last(p), "cancel");
  await flow;
});

test("View in step 2 fetches the file of the check, shows it in a pre.mono with one Back button, and Back returns to the same step 2 (ticks kept)", async () => {
  const L = libApi({ "POST /api/library/check": CHECK_MANY });
  const p = page({ api: L.api });
  p.box.fetch = async (url, init) => { p.box.fetches.push([url, init]); return { ok: true, status: 200, text: async () => "# Terraform review\nline two\n", json: async () => ({}) }; };
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const s2 = await asks(p, 2);
  const root = p.doc.createElement("div");
  for (const n of s2.opts.extra) root.appendChild(n);
  const labels = root.querySelectorAll("label.pfv-check");
  labels[0].querySelector("input").checked = false;
  labels[0].querySelector("input").onchange();
  const tf = root.querySelectorAll("div.lib-kvs").map(kvsRows)[2];
  tf[0].view.click(); // terraform-review's Instructions: SKILL.md and CHECKS.md
  const v = await asks(p, 3);
  assert.deepStrictEqual(p.box.fetches.map((f) => f[0]), [
    "/api/library/check/c3/file?path=" + encodeURIComponent("terraform-review/SKILL.md"),
    "/api/library/check/c3/file?path=" + encodeURIComponent("terraform-review/CHECKS.md"),
  ]);
  assert.strictEqual(v.opts.title, "terraform-review");
  assert.strictEqual(v.opts.confirmLabel, "Back");
  assert.strictEqual(v.opts.info, true, "one button: Cancel is hidden for an info dialog");
  assert.strictEqual(v.opts.cls, "lib-file");
  const holder = p.doc.createElement("div");
  for (const n of v.opts.extra) holder.appendChild(n);
  const pres = holder.querySelectorAll("pre.mono");
  assert.deepStrictEqual(pres.map((x) => x.textContent), ["# Terraform review\nline two\n", "# Terraform review\nline two\n"]);
  assert.deepStrictEqual(holder.querySelectorAll("p.lib-file-path").map((x) => x.textContent), ["SKILL.md", "CHECKS.md"]);
  answer(v, "confirm");
  const back = await asks(p, 4);
  assert.strictEqual(back.opts.title, "Add skills to the library?");
  assert.strictEqual(back.opts.confirmLabel, "Add 1 skill", "the ticks survived the round trip (incident-notes was unticked)");
  const root2 = p.doc.createElement("div");
  for (const n of back.opts.extra) root2.appendChild(n);
  assert.deepStrictEqual(root2.querySelectorAll("label.pfv-check").map((l) => l.querySelector("input").checked), [false, true, false]);
  answer(back, "cancel");
  await flow;
});

test("View in step 2: the Scripts button views the script paths, Extra settings views SKILL.md, the path is the skill's name, not its folder (a root skill too)", async () => {
  const root = { check: "c9", kind: "skill", where: "w", skills: [{ name: "r", path: "", files: 2, lines: 5, instructions: ["SKILL.md"], scripts: ["scripts/a.sh"], extra: ["hooks"], taken: false }] };
  const p = page({ api: libApi({ "POST /api/library/check": root }).api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const s2 = await asks(p, 2);
  kvsRows(s2.opts.extra[1])[3].view.click();
  const v1 = await asks(p, 3);
  answer(v1, "confirm");
  const s2b = await asks(p, 4);
  kvsRows(s2b.opts.extra[1])[4].view.click();
  const v2 = await asks(p, 5);
  answer(v2, "confirm");
  await asks(p, 6);
  assert.deepStrictEqual(p.box.fetches.map((f) => f[0]), ["/api/library/check/c9/file?path=r%2Fscripts%2Fa.sh", "/api/library/check/c9/file?path=r%2FSKILL.md"]);
  answer(last(p), "cancel");
  await flow;
});

test("View shows a fetch refusal in the dialog in place of the file text, and Back still returns", async () => {
  const p = page({ api: libApi({ "POST /api/library/check": CHECK_SKILL }).api });
  p.box.fetch = async (url) => { p.box.fetches.push([url]); return { ok: false, status: 404, text: async () => "", json: async () => ({ error: "That file is no longer here." }) }; };
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const s2 = await asks(p, 2);
  kvsRows(s2.opts.extra[1])[2].view.click();
  const v = await asks(p, 3);
  const holder = p.doc.createElement("div");
  for (const n of v.opts.extra) holder.appendChild(n);
  assert.strictEqual(holder.querySelectorAll("pre.mono").length, 0);
  assert.strictEqual(holder.querySelector("p.lib-help").className, "lib-help err");
  assert.strictEqual(holder.querySelector("p.lib-help").textContent, "That file is no longer here.");
  answer(v, "confirm");
  await asks(p, 4);
  answer(last(p), "cancel");
  await flow;
});

test("the View button is pending while the file loads (withPending, Loading…)", async () => {
  const p = page({ api: libApi({ "POST /api/library/check": CHECK_SKILL }).api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const s2 = await asks(p, 2);
  const view = kvsRows(s2.opts.extra[1])[2].view;
  p.box.pendings.length = 0;
  view.click();
  await asks(p, 3);
  assert.deepStrictEqual(p.box.pendings.map((x) => [x.el === view, x.label]), [[true, "Loading…"]]);
  answer(last(p), "confirm");
  await asks(p, 4);
  answer(last(p), "cancel");
  await flow;
});

test("a row's View opens SKILL.md of that entry from /api/library/entries/skill/<name>/file and Back closes it", async () => {
  const p = page();
  await p.lex("loadLibrary")();
  const [view] = rowsOf(p.body.children[1])[1].actions;
  view.click();
  const v = await asks(p, 1);
  assert.deepStrictEqual(p.box.fetches.map((f) => f[0]), ["/api/library/entries/skill/terraform-review/file?path=SKILL.md"]);
  assert.strictEqual(v.opts.title, "terraform-review");
  assert.strictEqual(v.opts.confirmLabel, "Back");
  assert.strictEqual(v.opts.info, true);
  const holder = p.doc.createElement("div");
  for (const n of v.opts.extra) holder.appendChild(n);
  assert.strictEqual(holder.querySelector("pre.mono").textContent, "file text of /api/library/entries/skill/terraform-review/file?path=SKILL.md");
  answer(v, "confirm");
  await tick();
  assert.strictEqual(p.box.asks.length, 1, "Back from a row's View opens nothing else");
});

test("Remove… asks as the design says (danger, Cancel and Remove, the projects it is on) and DELETEs, then reloads", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  await p.lex("loadLibrary")();
  L.calls.length = 0;
  const tf = ENTRIES.find((e) => e.name === "terraform-review");
  const flow = p.lex("libpRemove")(tf);
  const ask = await asks(p, 1);
  assert.deepStrictEqual(plain(ask.opts), {
    danger: true, title: "Remove terraform-review from the library?", body: "It is on in: infra-prod. Removing it turns it off there for new sessions.", confirmLabel: "Remove",
  });
  answer(ask, "confirm");
  await flow;
  assert.deepStrictEqual(L.calls.map((c) => c.slice(0, 2)), [["/api/library/entries/skill/terraform-review", "DELETE"], ["/api/library", "GET"]]);
});

test("Remove: several projects are listed in order; an entry no project uses says so; the MCP kind is in the path", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const two = p.lex("libpRemove")({ name: "docs-kb", kind: "mcp", on_in: ["infra-prod", "culipulse"] });
  const a = await asks(p, 1);
  assert.strictEqual(a.opts.body, "It is on in: infra-prod, culipulse. Removing it turns it off there for new sessions.");
  answer(a, "confirm");
  await two;
  assert.strictEqual(L.calls[0][0], "/api/library/entries/mcp/docs-kb");
  const none = p.lex("libpRemove")({ name: "incident-notes", kind: "skill", on_in: [] });
  const b = await asks(p, 2);
  assert.strictEqual(b.opts.body, "No project uses it.");
  assert.strictEqual(b.opts.title, "Remove incident-notes from the library?");
  answer(b, "cancel");
  await none;
  assert.strictEqual(L.calls.filter((c) => c[1] === "DELETE").length, 1, "Cancel deletes nothing");
  const noList = p.lex("libpRemove")({ name: "k", kind: "skill" });
  assert.strictEqual((await asks(p, 3)).opts.body, "No project uses it.", "no on_in at all");
  answer(last(p), "cancel");
  await noList;
});

test("a refused Remove (library_in_config) shows the server's words in #library-err and does not reload", async () => {
  const words = "infra-prod is set in config.json and uses this. Remove it there first.";
  const L = libApi({ "DELETE /api/library/entries/skill/terraform-review": refusal(words, "library_in_config", 409) });
  const p = page({ api: L.api });
  const flow = p.lex("libpRemove")({ name: "terraform-review", kind: "skill", on_in: ["infra-prod"] });
  answer(await asks(p, 1), "confirm");
  await flow;
  assert.strictEqual(p.err.textContent, words);
  assert.deepStrictEqual(L.calls.map((c) => c[1]), ["DELETE"]);
});

test("a name is encoded in every path the flows build", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpRemove")({ name: "a b/c", kind: "skill", on_in: [] });
  answer(await asks(p, 1), "confirm");
  await flow;
  assert.strictEqual(L.calls[0][0], "/api/library/entries/skill/a%20b%2Fc");
});

test("the dialogs' source: no querySelectorAll(...).find, no fake-DOM .parent, and every [Qn] string sits once in one constant", () => {
  const src = read("librarypage.js");
  assert.doesNotMatch(src, /querySelectorAll\([^)]*\)\s*\.find\(/);
  assert.doesNotMatch(src, /\.parent\b(?!Node|Element)/);
  for (const [word, why] of [
    ["Checking…", "Q2"], ["Add skills to the library?", "Q2"], ["\"Back\"", "Q2"], ["No project uses it.", "Q2"],
    ["It is on in: ", "Q2"], ["Removing it turns it off there for new sessions.", "Q2"],
    ["This is a live service: its owner can change what it offers at any time. It starts turned off in every project.", "Q1"],
    ["The library already has an entry named ", "Q5"],
  ]) {
    assert.strictEqual(src.split(word).length - 1, 1, why + " string " + JSON.stringify(word) + " appears in one place");
  }
});

test("the chip of a row with no sub-line still draws, in its own .c-sub (a script-holding entry with no description or source)", async () => {
  const bare = { name: "odd", kind: "skill", origin: "added", source: { type: "git" }, version: { commit: "abcdef1234" }, scripts: 2, extra: [], on_in: [] };
  const p = page({ api: async () => ({ entries: [bare] }) });
  await p.lex("loadLibrary")();
  const td = rowsOf(p.body.children[1])[0].act.parent.children[0];
  assert.deepStrictEqual(classes(td.children[1]), ["c-sub"]);
  assert.strictEqual(td.children[1].querySelector("span.chip").textContent, "runs 2 scripts");
  assert.strictEqual(td.children[1].children.length, 1, "nothing but the chip");
});

test("desktop.css: the add dialogs' rules (D2a/D2b) sit in the desktop block after .wide and .info, with the mock's widths and grid", () => {
  assert.strictEqual(decls(DESK, "#ask-modal.lib-check").get("width"), "560px");
  assert.strictEqual(decls(DESK, "#ask-modal.lib-file").get("width"), "720px");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-kvs").get("grid-template-columns"), "110px minmax(0, 1fr)");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-kvs .lib-warn").get("color"), "var(--amber)");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-kvs .link").get("margin-left"), "6px");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-help").get("color"), "var(--muted)");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-help.err").get("color"), "var(--red)");
  assert.ok(decls(DESK, "#ask-modal .lib-where").get("font-family").includes("mono"));
  const open = DESK.indexOf("@media (min-width: 701px)");
  for (const sel of ["#ask-modal.lib-check {", "#ask-modal.lib-file {"]) {
    const at = DESK.indexOf(sel);
    assert.ok(at > DESK.indexOf("#ask-modal.wide {") && at > DESK.indexOf("#ask-modal.info {") && at > open, sel + " comes after .wide and .info, inside the desktop block");
  }
  assert.strictEqual((DESK.match(/@media \(min-width: 701px\)/g) || []).length, 1);
});

// What a review of those dialogs found.
test("desktop.css: the many-skill step 2 scrolls inside the card (min-height 0, overflow-y auto), inside the desktop block", () => {
  const d = decls(DESK, "#ask-modal.lib-check #ask-extra");
  assert.strictEqual(d.get("min-height"), "0");
  assert.strictEqual(d.get("overflow-y"), "auto");
  const at = DESK.indexOf("#ask-modal.lib-check #ask-extra {");
  assert.ok(at > DESK.indexOf("@media (min-width: 701px)"));
  assert.ok(decls(DESK, "#ask-modal").get("overflow") === "hidden", "the card clips, which is why the list must scroll itself");
});

test("a check answer whose skills are all unusable goes back to step 1 with words, and throws nothing", async () => {
  const L = libApi({ "POST /api/library/check": { check: "c", kind: "skill", where: "w", skills: [null, {}, { path: "x" }] } });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const again = await asks(p, 2);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].className, "lib-help err");
  answer(again, "cancel");
  await flow;
  assert.deepStrictEqual(L.calls.map((c) => c[0]), ["/api/library/check"]);
});

test("step 1 opens nothing and touches nothing when another dialog is already open", async () => {
  const p = page({ api: libApi().api });
  // The other dialog's own input, with its own oninput.
  const other = p.byId["ask-input"];
  const mine = () => other.parent.children.filter((n) => classes(n).includes("lib-help")).length;
  const marker = () => {};
  other.oninput = marker;
  p.modal.open = true;
  p.box.askDialog = (opts) => { p.box.asks.push({ opts }); return Promise.resolve({ outcome: "cancel", value: "" }); }; // the real answer of a busy askDialog
  await p.lex("libpAddStart")();
  assert.strictEqual(mine(), 0, "no help line under the other dialog's input");
  assert.strictEqual(other.oninput, marker, "the other dialog's input handler is untouched");
  assert.strictEqual(p.box.asks.length, 0, "no dialog was asked for");
  assert.deepStrictEqual(p.box.apiCalls, []);
});

test("step 2 (skills or an MCP server) opens nothing and touches nothing when another dialog is already open", async () => {
  for (const [fn, res] of [["libpSkillStep", CHECK_MANY], ["libpMcpStep", CHECK_MCP]]) {
    const p = page({ api: libApi().api });
    const other = p.byId["ask-input"];
    const marker = () => {};
    other.oninput = marker;
    p.byId["ask-ok"].disabled = false;
    p.modal.open = true;
    p.box.askDialog = (opts) => { p.box.asks.push({ opts }); return Promise.resolve({ outcome: "cancel", value: "" }); };
    assert.strictEqual(await p.lex(fn)(res), "cancel", fn);
    assert.strictEqual(p.box.asks.length, 0, fn + ": no dialog was asked for");
    assert.strictEqual(other.oninput, marker, fn + ": the other dialog's input handler is untouched");
    assert.strictEqual(p.byId["ask-ok"].disabled, false, fn + ": the other dialog's OK is untouched");
  }
});

test("step 2 for an MCP server whose name prefill is empty titles itself with the host, not 'Add  to the library?'", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(Object.assign({}, CHECK_MCP, { name: "" }));
  const ask = await asks(p, 1);
  assert.ok(ask.opts.title.includes("mcp.example-kb.com"), ask.opts.title);
  assert.ok(!/  /.test(ask.opts.title), "no double space: " + JSON.stringify(ask.opts.title));
  answer(ask, "cancel");
  await flow;
});

// A partial add (R16) and every removal refusal.
const withBody = (err, body) => Object.assign(err, { body });

test("a partial add (the error carries added) reloads the list before the words, and goes back to step 1: the same check is not offered again", async () => {
  const words = "pre-flight could not be saved. 1 of 2 skills was added.";
  const err = withBody(refusal(words, "store_failed", 500), { error: words, code: "store_failed", added: [{ kind: "skill", name: "incident-notes" }] });
  const L = libApi({ "POST /api/library/check": CHECK_MANY, "POST /api/library/add": err });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  answer(await asks(p, 2), "confirm");
  const again = await asks(p, 3);
  assert.deepStrictEqual(L.calls.map((c) => c.slice(0, 2)), [["/api/library/check", "POST"], ["/api/library/add", "POST"], ["/api/library", "GET"]], "the list was read again, in this order");
  assert.strictEqual(again.opts.title, "Add from somewhere else", "step 1, not step 2 of the spent check");
  assert.strictEqual(again.opts.value, "https://github.com/o/r");
  const kids = again.input.parent.children;
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].className, "lib-help err");
  assert.strictEqual(kids[kids.indexOf(again.input) + 1].textContent, words);
  assert.strictEqual(p.body.children.length, 4, "the page was painted from the reload");
  answer(again, "cancel");
  await flow;
});

test("a partial add of an MCP name error also reloads and goes back to step 1 (a name word never reopens a spent check)", async () => {
  const err = withBody(refusal("Saved in part.", "name_taken", 409), { added: [{ kind: "mcp", name: "x" }] });
  const L = libApi({ "POST /api/library/check": CHECK_MCP, "POST /api/library/add": err });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://mcp.example-kb.com/mcp");
  answer(await asks(p, 2), "confirm", "docs-kb");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else");
  assert.ok(L.calls.some((c) => c[0] === "/api/library" && c[1] === "GET"));
  answer(again, "cancel");
  await flow;
});

test("an add error with an empty or absent added list does not reload", async () => {
  for (const body of [{ added: [] }, {}, null]) {
    const L = libApi({ "POST /api/library/check": CHECK_SKILL, "POST /api/library/add": withBody(refusal("No.", "too_many", 400), body) });
    const p = page({ api: L.api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://github.com/o/r");
    answer(await asks(p, 2), "confirm");
    answer(await asks(p, 3), "cancel");
    await flow;
    assert.deepStrictEqual(L.calls.map((c) => c[0]), ["/api/library/check", "/api/library/add"]);
  }
});

test("every removal refusal shows the server's own words in #library-err and does not reload (library_in_config, project_not_saved, library_newer)", async () => {
  for (const [code, words] of [
    ["library_in_config", "infra-prod and culipulse are set in config.json and use this. Remove them there first."],
    ["project_not_saved", "infra-prod could not be saved without this entry. Nothing was removed."],
    ["library_newer", "The library was written by a newer CuliBox."],
  ]) {
    const err = withBody(refusal(words, code, 409), { error: words, code, projects: ["infra-prod"] });
    const L = libApi({ "DELETE /api/library/entries/skill/terraform-review": err });
    const p = page({ api: L.api });
    const flow = p.lex("libpRemove")({ name: "terraform-review", kind: "skill", on_in: ["infra-prod"] });
    answer(await asks(p, 1), "confirm");
    await flow;
    assert.strictEqual(p.err.textContent, words, code);
    assert.deepStrictEqual(L.calls.map((c) => c[1]), ["DELETE"], code + ": no reload");
  }
});

// The long step 2 (Playwright check of the merged branch, 15 skills).
test("a step 2 opens at the top: the focus scroll of askDialog is undone on the list and on the body", async () => {
  for (const check of [CHECK_MANY, CHECK_SKILL, CHECK_MCP]) {
    const p = page({ api: libApi({ "POST /api/library/check": check }).api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://github.com/o/r");
    const ask = await asks(p, 2);
    assert.strictEqual(p.askExtra.scrollTop, 0, check.kind + ": the list is at its top");
    assert.strictEqual(p.askBody.scrollTop, 0, check.kind + ": the body is at its top");
    answer(ask, "cancel");
    await flow;
  }
});

test("a step 2 that comes back from View opens at the top too", async () => {
  const p = page({ api: libApi({ "POST /api/library/check": CHECK_SKILL }).api });
  const flow = p.lex("libpAddStart")();
  answer(await asks(p, 1), "confirm", "https://github.com/o/r");
  const s2 = await asks(p, 2);
  kvsRows(s2.opts.extra[1])[2].view.click();
  answer(await asks(p, 3), "confirm");
  await asks(p, 4);
  assert.strictEqual(p.askExtra.scrollTop, 0);
  assert.strictEqual(p.askBody.scrollTop, 0);
  answer(last(p), "cancel");
  await flow;
});

test("desktop.css: in the lib-check card only, .dlg-body is a clipping column, #ask-extra is the one scroller and the buttons keep their height", () => {
  const body = decls(DESK, "#ask-modal.lib-check .dlg-body");
  assert.strictEqual(body.get("display"), "flex");
  assert.strictEqual(body.get("flex-direction"), "column");
  assert.strictEqual(body.get("overflow"), "hidden");
  const extra = decls(DESK, "#ask-modal.lib-check #ask-extra");
  assert.strictEqual(extra.get("flex"), "1 1 auto");
  assert.strictEqual(extra.get("min-height"), "0");
  assert.strictEqual(extra.get("overflow-y"), "auto");
  assert.strictEqual(decls(DESK, "#ask-modal.lib-check .ask-actions").get("flex"), "none");
  // The same recipe as the app.css info card (the dialog's own 88vh cap bounds .dlg-body), and every selector names .lib-check.
  for (const sel of ["#ask-modal.lib-check .dlg-body", "#ask-modal.lib-check #ask-extra", "#ask-modal.lib-check .ask-actions"]) {
    assert.ok(DESK.indexOf(sel + " {") > DESK.indexOf("@media (min-width: 701px)"), sel + " is in the desktop block");
  }
});

// Security review L2: a skill's text can hold characters the reader cannot see (ASCII smuggling, bidi overrides, zero-width).
// View shows each as a marker built from its code point, as text only, and keeps newline, tab and ordinary text (non-ASCII too).
test("View shows every invisible or direction-changing character as a marker, text only", () => {
  const p = page();
  const show = p.lex("libpShowHidden");
  const cases = {
    "tag characters": ["a\u{E0041}\u{E007F}b", "a⟦U+E0041⟧⟦U+E007F⟧b"],
    "tag block start": ["\u{E0000}", "⟦U+E0000⟧"],
    "zero width": ["x\u200B\u200C\u200D\u2060\uFEFFy", "x⟦U+200B⟧⟦U+200C⟧⟦U+200D⟧⟦U+2060⟧⟦U+FEFF⟧y"],
    "bidi embeddings and overrides": ["\u202A\u202B\u202C\u202D\u202E", "⟦U+202A⟧⟦U+202B⟧⟦U+202C⟧⟦U+202D⟧⟦U+202E⟧"],
    "bidi isolates": ["\u2066\u2067\u2068\u2069", "⟦U+2066⟧⟦U+2067⟧⟦U+2068⟧⟦U+2069⟧"],
    "direction marks": ["\u200E\u200F\u061C", "⟦U+200E⟧⟦U+200F⟧⟦U+061C⟧"],
    "C0 controls": ["\u0000\u0001\r\u001B\u007F", "⟦U+0000⟧⟦U+0001⟧⟦U+000D⟧⟦U+001B⟧⟦U+007F⟧"],
    "C1 controls": ["\u0080\u0085\u009F", "⟦U+0080⟧⟦U+0085⟧⟦U+009F⟧"],
  };
  for (const [name, [raw, want]] of Object.entries(cases)) assert.strictEqual(show(raw), want, name);
  const plain = "# Title\n\tindented, café, 日本語, 🙂, \u00A0 and \u2028\n";
  assert.strictEqual(show(plain), plain, "newline, tab and visible text pass through");
  assert.strictEqual(show(""), "");
});

// L2b: the rest of the invisible class. Every Unicode format character (Cf), the variation selectors and the Hangul fillers are
// marked too; a CRLF line end is not a hidden character, a lone carriage return still is.
test("View also marks the other format characters, variation selectors and Hangul fillers", () => {
  const p = page();
  const show = p.lex("libpShowHidden");
  const mark = (cp) => "\u27E6U+" + cp.toString(16).toUpperCase().padStart(4, "0") + "\u27E7";
  const cps = [
    0x00AD, 0x180E, 0x2061, 0x2062, 0x2063, 0x2064, 0x206A, 0x206F, 0xFFF9, 0xFFFA, 0xFFFB, 0xE0001, // Cf
    0xFE00, 0xFE0F, 0xE0100, 0xE01EF, // variation selectors
    0x115F, 0x1160, 0x3164, 0xFFA0, // Hangul fillers
  ];
  for (const cp of cps) assert.strictEqual(show("a" + String.fromCodePoint(cp) + "b"), "a" + mark(cp) + "b", "U+" + cp.toString(16));
  assert.strictEqual(show("a\tb\nc"), "a\tb\nc", "tab and newline stay unmarked");
  assert.strictEqual(show("caf\u00E9 \u65E5\u672C\u8A9E \uD55C\uAE00 \u{1F642}"), "caf\u00E9 \u65E5\u672C\u8A9E \uD55C\uAE00 \u{1F642}", "visible text, Hangul syllables and emoji pass through");
});

// An emoji's own presentation selector is not hidden text: one U+FE0E or U+FE0F right after an emoji-type character stays unmarked.
test("View leaves an emoji's own presentation selector alone and marks every other variation selector", () => {
  const p = page();
  const show = p.lex("libpShowHidden");
  for (const e of ["\u26A0\uFE0F", "\u2714\uFE0F", "\u2764\uFE0F", "\u2764\uFE0E"]) assert.strictEqual(show(e), e, "unmarked: " + JSON.stringify(e));
  assert.strictEqual(show("a\uFE0F"), "a\u27E6U+FE0F\u27E7", "after a letter");
  assert.strictEqual(show("a\uFE0E"), "a\u27E6U+FE0E\u27E7", "after a letter, text selector");
  assert.strictEqual(show("\u26A0\uFE0F\uFE0F"), "\u26A0\uFE0F\u27E6U+FE0F\u27E7", "a second selector after the first");
  assert.strictEqual(show("\u26A0\uFE0F\uFE0E"), "\u26A0\uFE0F\u27E6U+FE0E\u27E7", "a run of different selectors");
  assert.strictEqual(show("\u26A0\uFE00"), "\u26A0\u27E6U+FE00\u27E7", "only FE0E and FE0F are an emoji's own");
  assert.strictEqual(show("\u26A0\u{E0100}"), "\u26A0\u27E6U+E0100\u27E7", "the supplementary selectors are marked after an emoji too");
  assert.strictEqual(show("\uFE0F"), "\u27E6U+FE0F\u27E7", "at the start");
  assert.strictEqual(show("\u{1F642}\uFE0F ok"), "\u{1F642}\uFE0F ok");
});

test("View: a CRLF line end is not marked, a lone carriage return still is", () => {
  const p = page();
  const show = p.lex("libpShowHidden");
  assert.strictEqual(show("---\r\nname: x\r\n---\r\n"), "---\r\nname: x\r\n---\r\n", "CRLF unmarked");
  assert.strictEqual(show("a\rb"), "a\u27E6U+000D\u27E7b", "a lone CR");
  assert.strictEqual(show("a\r"), "a\u27E6U+000D\u27E7", "a CR at the very end");
  assert.strictEqual(show("a\r\r\nb"), "a\u27E6U+000D\u27E7\r\nb", "only the CR that is not before the newline is marked");
});

test("the file dialog's pre holds the marked text; an error line is not changed", () => {
  const p = page();
  const v = p.lex("libpFileDialog")("t", [{ path: "SKILL.md", text: "do\u202Eit\u{E0041}" }, { path: "B.md", err: "no file" }]);
  void v;
  const ask = p.box.asks[0];
  const holder = p.doc.createElement("div");
  for (const n of ask.opts.extra) holder.appendChild(n);
  assert.deepStrictEqual(holder.querySelectorAll("pre.mono").map((x) => x.textContent), ["do⟦U+202E⟧it⟦U+E0041⟧"]);
});

// ---- 1c: the update states on the rows, Update / Update…, "What is new", the confirmations, Go back, step 2's Updates row ----------

const DAY = 86400000;
const ago = (d) => new Date(Date.now() - d * DAY).toISOString();
const ahead = (d) => new Date(Date.now() + d * DAY).toISOString();
const COMMIT_NEW = "c0ffee1234567890";
const COMMIT_OLD = "9f8e7d6c5b4a3210";
const skillEntry = (name, over) => Object.assign({
  name, kind: "skill", origin: "added", description: name + " does a thing",
  source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/" + name },
  version: { commit: "a1b2c3d4e5f6", tag: "v1.3.2", seen: ago(40) }, scripts: 0, extra: [], on_in: ["infra-prod"],
  update: { state: "none" },
}, over);
const UPD = {
  review: skillEntry("terraform-review", { update: { state: "offer", review: true, to: { commit: COMMIT_NEW, tag: "v1.4.0", seen: ago(20) } } }),
  text: skillEntry("incident-notes", { version: { commit: "a1b2c3d4e5f6", seen: new Date(2026, 10, 12, 12).toISOString() }, update: { state: "offer", to: { commit: COMMIT_NEW, seen: new Date(2026, 11, 3, 12).toISOString() } } }),
  wait: skillEntry("k8s-triage", { version: { commit: "a1b2c3d4e5f6", tag: "v0.9.0", seen: ago(40) }, update: { state: "waiting", offer_at: ahead(11), to: { commit: COMMIT_NEW, tag: "v0.9.1", seen: ago(3) } } }),
  back: skillEntry("cost-report", { on_in: ["culipulse"], version: { commit: "a1b2c3d4e5f6", tag: "v2.1.0", seen: ago(40), since: ago(2) }, previous: { commit: COMMIT_OLD, tag: "v2.0.3", seen: ago(90) } }),
  changed: skillEntry("runbook-style", { update: { state: "source_changed" } }),
  unreach: skillEntry("slo-review", { update: { state: "none", unreachable: true } }),
};
const updView = (entries, updates) => ({ entries, host: null, updates });
const UPD_VIEW = updView([ENTRIES[0], ...Object.values(UPD)], { on: true, offers: 2 });
const DOC_REVIEW = {
  from: { commit: "a1b2c3d4e5f6", tag: "v1.3.2" }, to: { commit: COMMIT_NEW, tag: "v1.4.0", seen: ago(20) }, review: true,
  items: [{ kind: "new_script", path: "scripts/plan-check.sh" }, { kind: "new_setting", key: "allowed-tools", value: "Bash(terraform plan:*)" }],
  text: true, used_by: ["infra-prod", "culipulse"],
};
const DOC_TEXT = { from: { commit: "a1b2c3d4e5f6" }, to: { commit: COMMIT_NEW, seen: new Date(2026, 11, 3, 12).toISOString() }, review: false, items: [], text: true, used_by: ["infra-prod"] };

// A page over an api that answers by "METHOD path" and records every call [path, method, body].
function updPage(view, answers) {
  const calls = [];
  const api = async (pth, o) => {
    const method = (o && o.method) || "GET";
    calls.push([pth, method, o && o.body ? JSON.parse(o.body) : undefined]);
    const a = answers && answers[method + " " + pth];
    if (a instanceof Error) throw a;
    if (a !== undefined) return a;
    return method === "GET" && pth === "/api/library" ? view : { entry: {} };
  };
  const p = page({ api });
  p.calls = calls;
  return p;
}
const skillRow = (p, name) => p.body.children[1].querySelectorAll("tbody.crow").find((tb) => tb.querySelector(".c-nm").textContent === name);
const nameCell = (tb) => tb.children[0].children[0];
const stateLines = (tb) => nameCell(tb).querySelectorAll("div.lib-ustate");
const BASE = "/api/library/entries/skill/";

test("an offer: the Name cell has a chip line (chip.chip-needs, then the offered version in the muted text); the Version cell keeps the current version only", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  for (const [name, ver, now] of [["terraform-review", "v1.4.0", "v1.3.2"], ["incident-notes", "3 Dec 2026", "12 Nov 2026"]]) {
    const tb = skillRow(p, name);
    const lines = stateLines(tb);
    assert.strictEqual(lines.length, 1, name);
    assert.deepStrictEqual(classes(lines[0]), ["c-sub", "lib-ustate"]);
    assert.deepStrictEqual(classes(lines[0].children[0]), ["chip", "chip-needs"]);
    assert.strictEqual(lines[0].children[0].textContent, "Update available");
    assert.strictEqual(ownText(lines[0]), " " + ver);
    // After the name and the description: the lines are the last children of the cell.
    assert.deepStrictEqual(nameCell(tb).children.map((n) => n.tag + "." + classes(n)[0]).slice(0, 2), ["div.c-main", "div.c-sub"]);
    assert.strictEqual(nameCell(tb).children[nameCell(tb).children.length - 1], lines[0]);
    const vcell = tb.children[0].children[2];
    assert.strictEqual(vcell.children.length, 1, "the Version cell is one line: no sub-line");
    assert.strictEqual(vcell.textContent, now);
  }
});

test("the other states are one muted line each under the description: waiting, source changed (amber), could not check; no chip, no action", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  const one = (name) => { const l = stateLines(skillRow(p, name)); assert.strictEqual(l.length, 1, name); return l[0]; };
  const w = one("k8s-triage");
  assert.strictEqual(w.textContent, "v0.9.1 seen 3 days ago. Offered on " + p.lex("libuOfferDate")(ahead(11), Date.now()) + ".");
  assert.deepStrictEqual(classes(w), ["c-sub", "lib-ustate"]);
  const a = one("runbook-style");
  assert.strictEqual(a.textContent, "The source changed. The version you have still works; check before updating.");
  assert.deepStrictEqual(classes(a), ["c-sub", "lib-ustate", "lib-warn"], "amber is a class on the line");
  const u = one("slo-review");
  assert.strictEqual(u.textContent, "could not check for updates");
  assert.deepStrictEqual(classes(u), ["c-sub", "lib-ustate"]);
  for (const name of ["k8s-triage", "runbook-style", "slo-review"]) {
    assert.strictEqual(skillRow(p, name).querySelector("span.chip"), null, name + ": no chip");
    assert.strictEqual(skillRow(p, name).children[0].children[4].querySelectorAll("div.ent-act").length, 1, name + ": no Update line");
  }
});

test("after an update: 'Updated 2 days ago' on one line and the link 'Go back to the previous version' on the next, no separator (mock C1)", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  const lines = stateLines(skillRow(p, "cost-report"));
  assert.strictEqual(lines.length, 2);
  assert.deepStrictEqual(lines.map((l) => classes(l).join(" ")), ["c-sub lib-ustate", "c-sub lib-ustate"]);
  assert.strictEqual(lines[0].textContent, "Updated 2 days ago", "no dot after the date");
  assert.strictEqual(lines[0].querySelector("button"), null);
  const link = lines[1].querySelector("button.link");
  assert.strictEqual(link.textContent, "Go back to the previous version");
  assert.strictEqual(link.type, "button");
  assert.strictEqual(lines[1].children.length, 1);
  assert.strictEqual(lines[1].textContent, "Go back to the previous version", "nothing but the link on its line");
  assert.strictEqual(skillRow(p, "cost-report").children[0].children[2].textContent, "v2.1.0", "the Version cell has only the current version");
});

test("each Go back link is named for its row, as the Update button is, and the visible words are unchanged", async () => {
  const p = updPage(updView([UPD.back, Object.assign({}, UPD.back, { name: "other-skill" })], { on: true, offers: 0 }));
  await p.lex("loadLibrary")();
  const labels = ["cost-report", "other-skill"].map((n) => skillRow(p, n).querySelector("button.link"));
  assert.deepStrictEqual(labels.map((b) => b.getAttribute("aria-label")), ["Go back to the previous version of cost-report", "Go back to the previous version of other-skill"]);
  assert.deepStrictEqual(labels.map((b) => b.textContent), ["Go back to the previous version", "Go back to the previous version"]);
});

test("an offer row has two .ent-act lines; a plain skill row has no state line and one .ent-act", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  const tb = skillRow(p, "terraform-review");
  assert.strictEqual(tb.children[0].children[4].querySelectorAll("div.ent-act").length, 2);
  const plain1 = updPage(updView([skillEntry("plain")], { on: true, offers: 0 }));
  await plain1.lex("loadLibrary")();
  assert.strictEqual(stateLines(skillRow(plain1, "plain")).length, 0);
  assert.strictEqual(skillRow(plain1, "plain").children[0].children[4].children.length, 1);
});

test("Update… (review) and Update (text only) are btn btn-sm (secondary, not ghost) on a second .ent-act line under View and Remove…", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  for (const [name, label] of [["terraform-review", "Update…"], ["incident-notes", "Update"]]) {
    const act = skillRow(p, name).children[0].children[4];
    assert.deepStrictEqual(act.children.map((c) => classes(c).join(" ")), ["ent-act", "ent-act lib-act2"]);
    assert.deepStrictEqual(act.children[0].querySelectorAll("button").map((b) => b.textContent), ["View", "Remove…"]);
    const b = act.children[1].children[0];
    assert.strictEqual(act.children[1].children.length, 1);
    assert.strictEqual(b.textContent, label);
    assert.strictEqual(b.className, "btn btn-sm");
    assert.strictEqual(b.type, "button");
    assert.strictEqual(b.getAttribute("aria-label"), "Update " + name);
  }
});

test("one muted line under the MCP servers head (W7) when the update service is there; the Skills head line (W31) only when updates.on is false", async () => {
  const sec = (p, i) => p.body.children[i];
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  // Every MCP server here is CuliBox's: the head says it, and W7's line is not said a second time (UI simplify slice E).
  assert.deepStrictEqual(sec(p, 0).children.map((n) => n.tag), ["div", "table"]);
  assert.match(sec(p, 0).children[0].textContent, /From CuliBox, updated with it/);
  const mine = updPage(updView([ENTRIES[0], ENTRIES[4]], { on: true, offers: 0 }));
  await mine.lex("loadLibrary")();
  assert.strictEqual(sec(mine, 0).children[1].className, "lib-headnote");
  assert.strictEqual(sec(mine, 0).children[1].textContent, "Servers from CuliBox are updated with CuliBox.");
  assert.deepStrictEqual(sec(p, 1).children.map((n) => n.tag), ["div", "table"], "the check is on: no line under Skills");
  const off = updPage(updView([ENTRIES[0], UPD.back], { on: false, offers: 0 }));
  await off.lex("loadLibrary")();
  assert.deepStrictEqual(sec(off, 1).children.map((n) => n.tag), ["div", "p", "table"]);
  assert.strictEqual(sec(off, 1).children[1].className, "lib-headnote");
  assert.strictEqual(sec(off, 1).children[1].textContent, "Updates are not checked. It is turned off in config.json.");
  assert.deepStrictEqual(sec(off, 0).children.map((n) => n.tag), ["div", "table"], "said in the head instead");
  // No update service (the 1a page): neither line.
  const bare = updPage(VIEW);
  await bare.lex("loadLibrary")();
  assert.deepStrictEqual(sec(bare, 0).children.map((n) => n.tag), ["div", "table"]);
  assert.deepStrictEqual(sec(bare, 1).children.map((n) => n.tag), ["div", "table"]);
  // updates present with on:true or on missing: no Skills line.
  const noOn = updPage(updView([UPD.back], { offers: 0 }));
  await noOn.lex("loadLibrary")();
  assert.deepStrictEqual(sec(noOn, 1).children.map((n) => n.tag), ["div", "table"]);
});

test("J4: with the check off the Go back link stays (the stored previous version), and no offer or state line is drawn", async () => {
  const e = Object.assign({}, UPD.back, { update: { state: "off" } });
  const p = updPage(updView([e], { on: false, offers: 0 }));
  await p.lex("loadLibrary")();
  const lines = stateLines(skillRow(p, "cost-report"));
  assert.strictEqual(lines.length, 2, "the date line and the link line, nothing else");
  assert.ok(lines[1].querySelector("button.link"));
});

test("Update… fetches the view (behind the pending line) and opens What is new before anything is posted", async () => {
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: DOC_REVIEW });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  const btn = skillRow(p, "terraform-review").children[0].children[4].children[1].children[0];
  btn.click();
  const ask = await asks(p, 1);
  assert.deepStrictEqual(p.calls, [[BASE + "terraform-review/update", "GET", undefined]]);
  assert.deepStrictEqual(p.box.pendings.map((x) => [x.el === btn, x.label]), [[true, "Loading…"]]);
  const o = ask.opts;
  assert.strictEqual(o.title, "What is new in terraform-review");
  assert.strictEqual(o.confirmLabel, "Update");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.focusCancel, true, "J1: focus on Cancel");
  assert.strictEqual(o.wide, true);
  assert.strictEqual(o.cls, "lib-check");
  const [where, items] = o.extra;
  assert.deepStrictEqual([where.tag, where.className, where.textContent], ["p", "lib-where", "v1.3.2 → v1.4.0"]);
  assert.strictEqual(items.className, "lib-kvs lib-news");
  assert.deepStrictEqual(items.children.map((n) => [n.className, ownText(n), n.querySelector("button.link").textContent]), [
    ["t-md lib-warn", "New script: scripts/plan-check.sh", "View"],
    ["t-md lib-warn", "New setting: runs these tools without asking: Bash(terraform plan:*)", "View"],
  ]);
  assert.deepStrictEqual(plain(o.notes), [["Everything else that changed is text."], ["Used by: infra-prod, culipulse. Sessions that are running keep the version they started with."]]);
  // Cancel updates nothing and reloads nothing; the only request is the record of the close (#446).
  answer(ask, "cancel");
  await tick();
  assert.deepStrictEqual(p.calls.map((c) => c.slice(0, 2)), [[BASE + "terraform-review/update", "GET"], [BASE + "terraform-review/declined", "POST"]], "the view, then the declined record");
  // The button is usable again.
  btn.click();
  await asks(p, 2);
  answer(last(p), "cancel");
});

test("What is new: Update posts {to, review: true} and reloads the list", async () => {
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: DOC_REVIEW });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "terraform-review").children[0].children[4].children[1].children[0].click();
  answer(await asks(p, 1), "confirm");
  for (let i = 0; i < 20 && p.calls.length < 3; i++) await tick();
  assert.deepStrictEqual(p.calls.map((c) => c.slice(0, 2)), [[BASE + "terraform-review/update", "GET"], [BASE + "terraform-review/update", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(p.calls[1][2], { to: COMMIT_NEW, review: true });
});

test("View inside What is new shows the file of the offered version and comes back to What is new; a removed setting is viewed in the version it was in", async () => {
  const doc = Object.assign({}, DOC_REVIEW, { items: [{ kind: "new_script", path: "scripts/plan-check.sh" }, { kind: "removed_setting", key: "model" }] });
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: doc });
  await p.lex("loadLibrary")();
  skillRow(p, "terraform-review").children[0].children[4].children[1].children[0].click();
  const first = await asks(p, 1);
  const holder = p.doc.createElement("div");
  for (const n of first.opts.extra) holder.appendChild(n);
  const views = holder.querySelectorAll("button.link");
  views[0].click();
  const file = await asks(p, 2);
  assert.deepStrictEqual(p.box.fetches.map((f) => f[0]), [BASE + "terraform-review/file?path=scripts%2Fplan-check.sh&version=" + COMMIT_NEW]);
  assert.strictEqual(file.opts.info, true);
  assert.strictEqual(file.opts.cls, "lib-file");
  assert.strictEqual(file.opts.title, "terraform-review");
  assert.strictEqual(file.opts.confirmLabel, "Back");
  assert.strictEqual(p.modal.open, true);
  answer(file, "confirm");
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "What is new in terraform-review");
  assert.strictEqual(again.opts.focusCancel, true);
  assert.ok(!p.calls.some((c) => c[1] === "POST"), "viewing posts nothing");
  const holder2 = p.doc.createElement("div");
  for (const n of again.opts.extra) holder2.appendChild(n);
  holder2.querySelectorAll("button.link")[1].click();
  await asks(p, 4);
  assert.strictEqual(p.box.fetches[1][0], BASE + "terraform-review/file?path=SKILL.md&version=" + "a1b2c3d4e5f6");
  answer(last(p), "confirm");
  answer(await asks(p, 5), "cancel");
  await tick();
  assert.deepStrictEqual(p.calls.filter((c) => c[1] === "POST").map((c) => c[0]), [BASE + "terraform-review/declined"], "Cancel after viewing posts only the declined record");
});

test("a text-only Update fetches the view, opens the W29 confirmation before any POST, and Cancel sends nothing", async () => {
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "incident-notes/update"]: DOC_TEXT });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "incident-notes").children[0].children[4].children[1].children[0].click();
  const ask = await asks(p, 1);
  assert.deepStrictEqual(p.calls.map((c) => c.slice(0, 2)), [[BASE + "incident-notes/update", "GET"]]);
  const o = ask.opts;
  assert.strictEqual(o.title, "Update incident-notes to 3 Dec 2026?");
  assert.strictEqual(o.body, "Only its text changed.");
  assert.deepStrictEqual(plain(o.notes), [["Used by: infra-prod. Sessions that are running keep the version they started with."]]);
  assert.strictEqual(o.confirmLabel, "Update");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.focusCancel, undefined, "J1: the default focus (the confirm button)");
  assert.strictEqual(o.extra, undefined);
  answer(ask, "cancel");
  await tick();
  assert.deepStrictEqual(p.calls.map((c) => c[1]), ["GET"]);
  skillRow(p, "incident-notes").children[0].children[4].children[1].children[0].click();
  answer(await asks(p, 2), "confirm");
  for (let i = 0; i < 20 && p.calls.length < 4; i++) await tick();
  assert.deepStrictEqual(p.calls.slice(1).map((c) => c.slice(0, 2)), [[BASE + "incident-notes/update", "GET"], [BASE + "incident-notes/update", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(p.calls[2][2], { to: COMMIT_NEW, review: false });
});

test("a refusal (409) of the view or of the update reloads the list, then shows the server's words in #library-err, and sends nothing more", async () => {
  const words = "This update changed since you opened it. Open it again.";
  const refuse = (code) => Object.assign(new Error(words), { code, status: 409 });
  for (const code of ["update_changed", "no_update", "library_newer", "library_damaged"]) {
    // On the view.
    const v = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: refuse(code) });
    await v.lex("loadLibrary")();
    v.calls.length = 0;
    skillRow(v, "terraform-review").children[0].children[4].children[1].children[0].click();
    for (let i = 0; i < 10; i++) await tick();
    assert.strictEqual(v.err.textContent, words, code + ": the words survive the reload");
    assert.strictEqual(v.box.asks.length, 0, code + ": no dialog");
    assert.deepStrictEqual(v.calls.map((c) => [c[0], c[1]]), [[BASE + "terraform-review/update", "GET"], ["/api/library", "GET"]], code + ": the list was read again, nothing else");
    // On the update itself.
    const u = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: DOC_REVIEW, ["POST " + BASE + "terraform-review/update"]: refuse(code) });
    await u.lex("loadLibrary")();
    u.calls.length = 0;
    skillRow(u, "terraform-review").children[0].children[4].children[1].children[0].click();
    answer(await asks(u, 1), "confirm");
    for (let i = 0; i < 10; i++) await tick();
    assert.strictEqual(u.err.textContent, words, code);
    assert.deepStrictEqual(u.calls.map((c) => c[1]), ["GET", "POST", "GET"], code + ": the list was read again after the refusal, no second POST");
  }
});

test("a refused update leaves the page showing what the server says now (the stale offer is gone after the reload)", async () => {
  const words = "This update changed since you opened it. Open it again.";
  let reloads = 0;
  const gone = updView([skillEntry("terraform-review")], { on: true, offers: 0 });
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: Object.assign(new Error(words), { code: "no_update", status: 409 }) });
  const real = p.box.api;
  p.box.api = (pth, o) => (pth === "/api/library" && ++reloads > 1 ? (p.calls.push([pth, "GET"]), Promise.resolve(gone)) : real(pth, o));
  await p.lex("loadLibrary")();
  skillRow(p, "terraform-review").children[0].children[4].children[1].children[0].click();
  for (let i = 0; i < 10; i++) await tick();
  assert.strictEqual(skillRow(p, "terraform-review").querySelector("span.chip"), null, "no chip: the row was drawn again");
  assert.strictEqual(skillRow(p, "terraform-review").children[0].children[4].children.length, 1, "no Update button");
  assert.strictEqual(p.err.textContent, words);
});

test("clicking Update… twice while the view loads asks once", async () => {
  let release;
  const slow = new Promise((r) => { release = r; });
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: undefined });
  const real = p.box.api;
  p.box.api = (pth, o) => (pth === BASE + "terraform-review/update" && !o ? (p.calls.push([pth, "GET"]), slow) : real(pth, o));
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  const btn = skillRow(p, "terraform-review").children[0].children[4].children[1].children[0];
  btn.click();
  btn.click();
  release(DOC_REVIEW);
  await asks(p, 1);
  assert.strictEqual(p.calls.filter((c) => c[0].endsWith("/update")).length, 1);
  answer(last(p), "cancel");
});

test("Go back asks W30 (default focus), then posts the previous commit and reloads; Cancel sends nothing", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  const link = () => skillRow(p, "cost-report").querySelector("button.link");
  link().click();
  const ask = await asks(p, 1);
  const o = ask.opts;
  assert.strictEqual(o.title, "Go back to v2.0.3?");
  assert.strictEqual(o.body, "Used by: culipulse. Sessions that are running keep the version they started with.");
  assert.strictEqual(o.confirmLabel, "Go back");
  assert.strictEqual(o.cancelLabel, "Cancel");
  assert.strictEqual(o.focusCancel, undefined, "J1: the default focus (the confirm button)");
  assert.strictEqual(o.danger, undefined);
  answer(ask, "cancel");
  await tick();
  assert.deepStrictEqual(p.calls, [], "Cancel sends nothing");
  link().click();
  answer(await asks(p, 2), "confirm");
  for (let i = 0; i < 20 && p.calls.length < 2; i++) await tick();
  assert.deepStrictEqual(p.calls.map((c) => c.slice(0, 2)), [[BASE + "cost-report/back", "POST"], ["/api/library", "GET"]]);
  assert.deepStrictEqual(p.calls[0][2], { to: COMMIT_OLD });
});

test("clicking Go back twice asks once", async () => {
  const p = updPage(UPD_VIEW);
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  const link = skillRow(p, "cost-report").querySelector("button.link");
  link.click();
  link.click();
  await asks(p, 1);
  await tick();
  assert.strictEqual(p.box.asks.length, 1, "one dialog");
  answer(last(p), "confirm");
  for (let i = 0; i < 20 && p.calls.length < 2; i++) await tick();
  assert.strictEqual(p.calls.filter((c) => c[0].endsWith("/back")).length, 1, "one POST");
});

test("Go back with no project on: 'No project uses it.'; a refusal (no_previous) reloads, shows the server's words and posts nothing more", async () => {
  const words = "The previous version is no longer kept.";
  const e = Object.assign({}, UPD.back, { on_in: [] });
  const p = updPage(updView([e], { on: true, offers: 0 }), { ["POST " + BASE + "cost-report/back"]: Object.assign(new Error(words), { code: "no_previous", status: 409 }) });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "cost-report").querySelector("button.link").click();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.opts.body, "No project uses it.");
  answer(ask, "confirm");
  for (let i = 0; i < 10; i++) await tick();
  assert.strictEqual(p.err.textContent, words);
  assert.deepStrictEqual(p.calls.map((c) => c[1]), ["POST", "GET"], "the list is read again, then the words are shown");
});

test("step 2 of adding a skill: the Updates row follows Kind with the W36 words for each way the address follows", async () => {
  const cases = [
    [{ tag: "v1.2.3", follows: { kind: "tag", name: "v1.2.3" } }, "Newer versions, each after a 14-day wait"],
    [{ tag: "v1.2.3", follows: { kind: "ref", name: "v1.2.3" } }, "Newer versions, each after a 14-day wait"],
    [{ follows: { kind: "branch", name: "main" } }, "Changes to main, after a 14-day wait"],
    [{ tag: "stable", follows: { kind: "tag", name: "stable" } }, "None: this address names one fixed version"],
    [{ tag: "v1.2.3-rc1", follows: { kind: "tag", name: "v1.2.3-rc1" } }, "None: this address names one fixed version"],
    [{}, "None: this address names one fixed version"],
  ];
  for (const [extra, want] of cases) {
    const L = libApi({ "POST /api/library/check": Object.assign({}, CHECK_SKILL, extra) });
    const p = page({ api: L.api });
    const flow = p.lex("libpAddStart")();
    answer(await asks(p, 1), "confirm", "https://github.com/o/r");
    const ask = await asks(p, 2);
    const rows = kvsRows(ask.opts.extra[1]);
    assert.deepStrictEqual(rows.slice(0, 2).map((r) => [r.label, r.value, r.warn, !!r.view]), [["Kind", "Skill", false, false], ["Updates", want, false, false]], JSON.stringify(extra));
    answer(ask, "cancel");
    await flow;
  }
});

test("source: no querySelectorAll(...).find in the page's scripts (a NodeList has no .find), and the dialogs sit in libraryupdates.js", () => {
  for (const f of ["librarypage.js", "libraryupdates.js"]) assert.doesNotMatch(read(f), /querySelectorAll\([^)]*\)\s*\.find\(/, f);
  assert.match(read("libraryupdates.js"), /async function libuUpdate\(/);
  assert.match(read("libraryupdates.js"), /async function libuBack\(/);
});

test("desktop.css: the library updates block: the amber line needs the muted rule's own prefix, the chip leads its line, the Update button has its own line, the head line is muted with a rule", () => {
  const LIB = P + " #library";
  const muted = decls(DESK, LIB + " .ctab .c-sub");
  assert.strictEqual(muted.get("color"), "var(--muted)");
  assert.strictEqual(decls(DESK, LIB + " .ctab .c-sub.lib-warn").get("color"), "var(--amber)", "same prefix as the muted rule, declared after it");
  assert.ok(DESK.indexOf(LIB + " .ctab .c-sub.lib-warn {") > DESK.indexOf(LIB + " .ctab .c-sub {"), "later than the muted rule");
  assert.strictEqual(decls(DESK, LIB + " .ctab .c-sub.lib-ustate > .chip:first-child").get("margin-left"), "0");
  assert.strictEqual(decls(DESK, LIB + " .ctab .c-sub .link").get("font"), "inherit");
  assert.strictEqual(decls(DESK, LIB + " .ctab .ent-act.lib-act2").get("margin-top"), "4px");
  const head = decls(DESK, LIB + " .lib-headnote");
  assert.strictEqual(head.get("color"), "var(--muted)");
  assert.strictEqual(head.get("border-bottom"), "1px solid var(--line)");
  assert.strictEqual(head.get("padding"), "10px 16px");
  assert.strictEqual(decls(DESK, "#ask-modal .lib-news").get("grid-template-columns"), "minmax(0, 1fr)");
  const at = DESK.indexOf("/* library updates (1c");
  assert.ok(at > DESK.indexOf("@media (min-width: 701px)"), "inside the desktop block");
  assert.ok(DESK.indexOf("#ask-modal .lib-news {") > DESK.indexOf("#ask-modal .lib-kvs {"), ".lib-news comes after the .lib-kvs grid it overrides");
});

test("L1: the dialog and the posted review follow the reply's review, not the row's flag", async () => {
  // The row says text only (review false); the reply says review true (the version now adds a script): What is new opens, the post carries true.
  const p = updPage(UPD_VIEW, { ["GET " + BASE + "incident-notes/update"]: Object.assign({}, DOC_REVIEW, { to: { commit: COMMIT_NEW, seen: ago(5) } }) });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "incident-notes").children[0].children[4].children[1].children[0].click();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.opts.title, "What is new in incident-notes");
  assert.strictEqual(ask.opts.focusCancel, true);
  answer(ask, "confirm");
  for (let i = 0; i < 20 && p.calls.length < 3; i++) await tick();
  assert.deepStrictEqual(p.calls[1].slice(0, 2), [BASE + "incident-notes/update", "POST"]);
  assert.deepStrictEqual(p.calls[1][2], { to: COMMIT_NEW, review: true });
  // The other way: the row says review (Update…), the reply says text only: the text-only confirmation, review false.
  const q = updPage(UPD_VIEW, { ["GET " + BASE + "terraform-review/update"]: Object.assign({}, DOC_TEXT, { to: { commit: COMMIT_NEW, tag: "v1.4.0", seen: ago(5) } }) });
  await q.lex("loadLibrary")();
  q.calls.length = 0;
  skillRow(q, "terraform-review").children[0].children[4].children[1].children[0].click();
  const ask2 = await asks(q, 1);
  assert.strictEqual(ask2.opts.body, "Only its text changed.");
  answer(ask2, "confirm");
  for (let i = 0; i < 20 && q.calls.length < 3; i++) await tick();
  assert.deepStrictEqual(q.calls[1][2], { to: COMMIT_NEW, review: false });
});

test("M6: a reply with no to.commit (and no commit on the row) is a refusal: the list is read again, then the words are shown", async () => {
  const noCommit = updView([skillEntry("terraform-review", { update: { state: "offer", review: true, to: { tag: "v1.4.0", seen: ago(20) } } })], { on: true, offers: 1 });
  const p = updPage(noCommit, { ["GET " + BASE + "terraform-review/update"]: Object.assign({}, DOC_REVIEW, { to: {} }) });
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "terraform-review").children[0].children[4].children[1].children[0].click();
  for (let i = 0; i < 10; i++) await tick();
  assert.strictEqual(p.err.textContent, "CuliBox could not read the answer to this check. Try again.");
  assert.deepStrictEqual(p.calls.map((c) => c[1]), ["GET", "GET"], "the view, then the list");
  assert.strictEqual(p.box.asks.length, 0);
});

// ---- #446: closing "What is new" without updating is recorded (one POST .../declined {to}); nothing else sends it ----------------------

const DECLINED = BASE + "terraform-review/declined";
const callsTo = (p, path, method) => p.calls.filter((c) => c[0] === path && c[1] === method);
async function openNews(answers) {
  const p = updPage(UPD_VIEW, Object.assign({ ["GET " + BASE + "terraform-review/update"]: DOC_REVIEW }, answers));
  await p.lex("loadLibrary")();
  p.calls.length = 0;
  skillRow(p, "terraform-review").children[0].children[4].children[1].children[0].click();
  const ask = await asks(p, 1);
  assert.strictEqual(ask.opts.title, "What is new in terraform-review");
  return { p, ask };
}
const settle = async () => { for (let i = 0; i < 10; i++) await tick(); };

test("#446: Cancel, Esc and the cross on What is new post declined once with {to}, and no update", async () => {
  // askDialog resolves every one of the three as outcome "cancel" (shell.js: Cancel, x and Esc all close with "cancel").
  const { p, ask } = await openNews();
  answer(ask, "cancel");
  await settle();
  const posts = p.calls.filter((c) => c[1] === "POST");
  assert.deepStrictEqual(posts.map((c) => c.slice(0, 2)), [[DECLINED, "POST"]], "one request");
  assert.deepStrictEqual(posts[0][2], { to: COMMIT_NEW });
  assert.strictEqual(callsTo(p, BASE + "terraform-review/update", "POST").length, 0, "no update");
  assert.strictEqual(p.err.textContent, "");
});

test("#446: confirming What is new posts the update and no declined", async () => {
  const { p, ask } = await openNews();
  answer(ask, "confirm");
  await settle();
  assert.deepStrictEqual(callsTo(p, BASE + "terraform-review/update", "POST").map((c) => c[2]), [{ to: COMMIT_NEW, review: true }]);
  assert.strictEqual(callsTo(p, DECLINED, "POST").length, 0);
});

test("#446: viewing a file inside What is new is not a cancel: nothing is posted until the dialog is closed, then once", async () => {
  const { p, ask } = await openNews();
  // The View link closes the dialog to show the file (outcome "cancel", with the file dialog on its way), then it opens again.
  const holder = p.doc.createElement("div");
  for (const n of ask.opts.extra) holder.appendChild(n);
  holder.querySelectorAll("button.link")[0].click();
  const file = await asks(p, 2);
  assert.strictEqual(file.opts.info, true);
  assert.strictEqual(p.calls.filter((c) => c[1] === "POST").length, 0, "the View detour posts nothing");
  answer(file, "confirm");
  const again = await asks(p, 3);
  assert.strictEqual(p.calls.filter((c) => c[1] === "POST").length, 0, "back in What is new: still nothing");
  answer(again, "cancel");
  await settle();
  assert.strictEqual(callsTo(p, DECLINED, "POST").length, 1);
});

test("#446: the text-only confirmation and Go back send nothing when cancelled (option A)", async () => {
  const q = updPage(UPD_VIEW, { ["GET " + BASE + "incident-notes/update"]: DOC_TEXT });
  await q.lex("loadLibrary")();
  q.calls.length = 0;
  skillRow(q, "incident-notes").children[0].children[4].children[1].children[0].click();
  const ask = await asks(q, 1);
  assert.strictEqual(ask.opts.body, "Only its text changed.");
  answer(ask, "cancel");
  await settle();
  assert.deepStrictEqual(q.calls.filter((c) => c[1] === "POST"), []);
  // Go back.
  const b = updPage(UPD_VIEW);
  await b.lex("loadLibrary")();
  b.calls.length = 0;
  const entry = UPD_VIEW.entries.find((e) => e.name === "cost-report");
  const flow = b.lex("libuBack")(entry);
  answer(await asks(b, 1), "cancel");
  await flow;
  await settle();
  assert.deepStrictEqual(b.calls.filter((c) => c[1] === "POST"), []);
});

test("#446: a failing declined POST shows nothing, and the page does not wait for it", async () => {
  const failing = await openNews({ ["POST " + DECLINED]: refusal("This update changed since you opened it. Open it again.", "update_changed", 409) });
  answer(failing.ask, "cancel");
  await settle();
  assert.strictEqual(callsTo(failing.p, DECLINED, "POST").length, 1);
  assert.strictEqual(failing.p.err.textContent, "", "no error shown");
  assert.deepStrictEqual(failing.p.calls.map((c) => c[1]), ["GET", "POST"], "the view and the declined POST: the list is not read again");
  // A request that never answers does not hold the page: the next click opens What is new again.
  const hung = await openNews({ ["POST " + DECLINED]: new Promise(() => {}) });
  answer(hung.ask, "cancel");
  await settle();
  hung.p.box.asks.length = 0;
  skillRow(hung.p, "terraform-review").children[0].children[4].children[1].children[0].click();
  await asks(hung.p, 1);
});

// The actions column's hidden label is position: absolute. With no positioned box around it the label counts to the document's height, and
// the wheel moves the whole app off the screen under a long list.
test("a Settings page holds its hidden labels: the box that scrolls is positioned", () => {
  assert.match(read("app.css"), /^ {4}\.dbd\.pad \{[^}]*overflow-y: auto;[^}]*position: relative;[^}]*\}$/m);
});
