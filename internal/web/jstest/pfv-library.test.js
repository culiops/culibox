"use strict";
// pfv-library.js: the Library block of the project page (read view and editor). The real profilepage.js and its model scripts run
// in a vm context with NO require (the way the browser runs them) against the minimal fake DOM profilepage.test.js uses; the
// Library's own scripts (accessmodel.js, librarymodel.js, librarypage.js, pfv-library.js) load beside them.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");
const CRED = read("credentials.js");
function credFn(name) {
  const at = CRED.indexOf("function " + name + "(");
  assert.ok(at >= 0, name + " is in credentials.js");
  return CRED.slice(at, CRED.indexOf("\n}\n", at) + 2);
}
function appFn(name) {
  const at = APP.indexOf("function " + name + "(");
  assert.ok(at >= 0, name + " is in app.js");
  return APP.slice(at, APP.indexOf("\n}\n", at) + 2);
}

class Text { constructor(t) { this.text = String(t); this.parent = null; } get textContent() { return this.text; } }
class Node {
  constructor(tag) {
    this.tag = tag; this.children = []; this.parent = null; this.own = "";
    this.className = ""; this.attrs = {}; this.dataset = {}; this.hidden = false; this.disabled = false; this.handlers = {};
    const self = this;
    // Only what a test reads back: the custom properties a script sets on an element's style.
    this.style = { props: {}, setProperty: (k, v) => { self.style.props[k] = v; } };
    const set = () => new Set(self.className.split(/\s+/).filter(Boolean));
    this.classList = {
      contains: (c) => set().has(c),
      add: (c) => { const s = set(); s.add(c); self.className = [...s].join(" "); },
      remove: (c) => { const s = set(); s.delete(c); self.className = [...s].join(" "); },
      toggle: (c, on) => { const s = set(); if (on === undefined ? !s.has(c) : on) s.add(c); else s.delete(c); self.className = [...s].join(" "); },
    };
  }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  // A layout model for one thing: the "+ Add" picker's list is 50px tall per option that is shown (neither it nor its group hidden).
  get offsetHeight() {
    if (!this.className.split(/\s+/).includes("pfv-pick-list")) return 0;
    return 50 * this.all((n) => n.tag === "button" && !n.hidden && !(n.parent && n.parent.hidden)).length;
  }
  set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = String(v); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "class") this.className = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  appendChild(c) { if (typeof c === "string") c = new Text(c); if (c.parent) c.parent.children.splice(c.parent.children.indexOf(c), 1); c.parent = this; this.children.push(c); return c; }
  append(...cs) { cs.forEach((c) => this.appendChild(c)); }
  replaceChildren(...cs) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = ""; cs.forEach((c) => this.appendChild(c)); }
  addEventListener(ev, fn) { (this.handlers[ev] = this.handlers[ev] || []).push(fn); }
  contains(n) { for (let x = n; x; x = x.parent) if (x === this) return true; return false; }
  // As a browser: only a control takes focus (a div, a fieldset or a paragraph does not), so a test cannot pass on a focus that never landed.
  focus(opts) {
    if (!["input", "select", "textarea", "button"].includes(this.tag) && !("tabindex" in this.attrs)) return;
    if (this.disabled) return;
    Node.focused = this;
    this.focusOpts = opts;
    for (const f of (this.handlers.focus || []).slice()) f({ target: this });
  }
  click() { if (this.onclick) return this.onclick({ target: this }); }
  all(pred, out = []) { for (const c of this.children) { if (!(c instanceof Node)) continue; if (pred(c)) out.push(c); c.all(pred, out); } return out; }
}
const hasCls = (cls) => (n) => n.className.split(/\s+/).includes(cls);
const byCls = (root, cls) => root.all(hasCls(cls));
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const byText = (root, tag, text) => root.all((n) => n.tag === tag && n.textContent.trim() === text);
// The page head's title and its one line: every profile-page head (the overview, New profile, Duplicate) is the kit's h1.page-title and p.page-desc.
const titles = (root) => texts(root, "page-title");
const subs = (root) => texts(root, "page-desc");
const classesOf = (n) => n.className.split(/\s+/).filter(Boolean);
// A block's label as words: Advanced's label also holds its count under the name (span.pfv-advst), which is not part of the name.
const labelName = (l) => l.own;
const labelNames = (root) => byCls(root, "pfv-label").map(labelName);

const ACCT = require("../static/accounts.js");
const PENDING = require("../static/pending.js");
const SCHEMA = () => { const p = require("../static/profileform.js").schemaPin(); p.pin("sch-1"); return p; };
const tick = () => new Promise((r) => setImmediate(r));

// The fixture library: four MCP servers and three skills (one of them every box's, which gets no tick), as GET /api/library answers.
const mcp = (name, description, over) => Object.assign({ name, kind: "mcp", origin: "shipped", description, source: { type: "image" }, version: {}, scripts: 0, extra: [], on_in: [] }, over);
const ENTRIES = [
  mcp("grafana", "Dashboards, metrics and logs from your Grafana", { provider: "grafana", provider_label: "Grafana" }),
  mcp("sentry", "Errors and issues from Sentry", { provider: "sentry", provider_label: "Sentry" }),
  mcp("atlassian", "Jira issues and Confluence pages", { provider: "atlassian", provider_label: "Atlassian" }),
  mcp("playwright", "A browser the agent can drive", { every_box: true }),
  { name: "docs-kb", kind: "mcp", origin: "added", source: { type: "url", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com" }, version: {}, scripts: 0, extra: [], on_in: ["infra-prod"] },
  { name: "pre-flight", kind: "skill", origin: "shipped", description: "Assess the risk of a production change before applying it", source: { type: "image" }, version: {}, scripts: 0, extra: [], on_in: [] },
  { name: "terraform-review", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/terraform-review" }, version: {}, scripts: 0, extra: [], on_in: [] },
  { name: "incident-notes", kind: "skill", origin: "added", source: { type: "git", repo: "https://github.com/example-org/agent-skills", path: "skills/incident-notes" }, version: {}, scripts: 1, extra: [], on_in: [] },
];
const META_TOKENS = [
  { name: "grafana", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] },
  { name: "sentry-a", provider: "sentry", label: "Sentry", hosts: [{ host: "sentry.io", port: 443 }] },
  { name: "sentry-b", provider: "sentry", label: "Sentry", hosts: [{ host: "sentry.io", port: 443 }] },
];
const PICKS = [
  { kind: "mcp", name: "grafana" }, { kind: "mcp", name: "sentry" }, { kind: "mcp", name: "docs-kb" },
  { kind: "skill", name: "pre-flight" }, { kind: "skill", name: "terraform-review" },
];
const doc = (over) => Object.assign({ name: "infra-prod", bin: "claude", runtime: "box", default_cwd: "/home/agent/work", tokens: ["grafana"], library: PICKS.map((p) => Object.assign({}, p)), rev: "r1" }, over);
const row = (over) => Object.assign({ name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/agent/work", tokens: ["grafana"], binding_hosts: ["grafana.example.com"], library: PICKS }, over);

// One page: the real model scripts, profilepage.js and the Library's scripts, and stand-ins for what app.js owns.
function page(over) {
  const calls = [];
  const els = { "pf-navlist": new Node("div"), "pfv-in": new Node("div"), "settings-modal": new Node("dialog") };
  els["settings-modal"].classList.add("as-page");
  // The Credentials drawer's parts (index.html), for the "New service token" item.
  for (const id of ["cred-drawer", "cred-scrim", "cred-drawer-head", "cred-drawer-body", "cred-drawer-foot", "cred-drawer-status"]) {
    els[id] = new Node("div");
    els[id].setAttribute("tabindex", "-1");
    els[id].querySelectorAll = () => [];
  }
  const dom = {
    createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t), createTextNode: (t) => new Text(t),
    getElementById: (id) => els[id] || els["pfv-in"].all((n) => n.id === id)[0] || null,
    // keptview.js finds its sections on the page by their class.
    querySelectorAll: (sel) => els["pfv-in"].all((n) => n.className.split(/\s+/).includes(sel.slice(1))),
    listeners: {}, addEventListener(ev, fn) { (dom.listeners[ev] = dom.listeners[ev] || []).push(fn); },
    get activeElement() { return Node.focused || null; },
  };
  Node.focused = null;
  const box = Object.assign({
    document: dom, console, Promise, JSON, Date, Math, Array, Object, Set, String, Number, setTimeout, clearTimeout,
    window: { HOME_DIR: "/home/agent" }, cloneUnavailable: "", pageLeaveHook: null,
    profiles: [row()], profilesLoaded: true, selectedProfile: "", metaLoaded: true,
    boxRuntime: "runc", boxUnavailableReason: "", bundleImports: true, optionDefs: [],
    accountsCache: [], acctChoices: ACCT.acctChoices, acctCanonical: ACCT.acctCanonical, acctPickerValue: ACCT.acctPickerValue, ACCT_DEFAULT: ACCT.ACCT_DEFAULT,
    withPending: PENDING.withPending, libGets: [], puts: [], toasts: [], calls, asked: [], docs: { "infra-prod": doc() }, revN: 1,
    pfSchema: SCHEMA(), awscEntries: [], stEntries: META_TOKENS, ghApps: [], pfCredsView: { store: { initialized: true, locked: false }, aws: [] }, secretSources: [],
    refreshCredLists: async () => {},
    api: async (p, opt) => {
      const method = (opt && opt.method) || "GET";
      if (method === "GET" && p === "/api/library") { box.libGets.push(p); if (box.libGets.length > 25) return new Promise(() => {}); /* a re-ask loop stops here, so a test fails instead of hanging */ if (box.libFail) throw box.libFail; return { entries: box.libEntries || ENTRIES, host: null }; }
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/kept$/.test(p)) return { stores: [] };
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/branches$/.test(p)) return { repo: "/r", base: "main", branches: [], on_base: [] };
      if (method === "GET" && p.startsWith("/api/workspace/check?")) return null;
      if (method === "POST" && /^\/api\/profiles\/[^/]+\/keep-hosts$/.test(p)) return { hosts: [], history: true, truncated: false };
      calls.push(method + " " + p);
      const m = /^\/api\/profiles\/([^/]+)$/.exec(p);
      const name = m ? decodeURIComponent(m[1]) : "";
      if (m && method === "GET") return box.docs[name];
      if (m && method === "PUT") {
        const body = JSON.parse(opt.body);
        box.puts.push(body);
        const kept = Object.assign({}, body, { rev: "r" + (++box.revN) + "0" });
        delete kept.schema;
        box.docs[name] = kept;
        return { rev: kept.rev };
      }
      return null;
    },
    openSettings: (tab) => { calls.push("openSettings:" + tab); },
    loadProfiles: async () => true, refreshProfilesQuiet: async () => {},
    askChoice: async () => "confirm", askConfirm: async (o) => { box.asked.push(o); return true; },
    openSpawnDialog: () => {}, setDialogError: () => {}, closeDialogFromUI: () => {},
    showToast: (m, o) => { box.toasts.push([m, o && o.error ? "error" : ""]); },
    copyText: (t, done) => { done(true); },
    createWsPicker: (opts) => ({ value: () => "", set: () => {}, open: () => {}, close: () => {}, isOpen: () => false, destroy: () => {}, opts }),
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "kitmenu.js", "fsops.js", "handbackmodel.js", "workhome.js", "workmode.js", "sessionrow.js", "spawnpreview.js", "spawnform.js", "boxlogin.js", "tier.js", "profileform.js", "tierpick.js", "copydialog.js", "vmfolders.js", "importsmodel.js", "envrows.js", "profileview.js", "profileedit.js", "settingshead.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  for (const fn of ["buildSeg", "optApplies"]) new vm.Script(appFn(fn), { filename: "app.js:" + fn }).runInContext(ctx);
  // The page's disabled-with-reason helper (credentials.js), as source: the real function, not a copy.
  new vm.Script(credFn("setDisabledReason"), { filename: "credentials.js:setDisabledReason" }).runInContext(ctx);
  for (const f of ["accessmodel.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js", "keephosts.js", "invisiblechars.js", "camehome.js", "safetyhome.js", "keptview.js", "camehomepage.js", "profilepage.js", "pfv-workspace.js", "pfv-cloud.js", "pfv-advanced.js", "pfv-library.js", "pfv-new.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  return { box, els, calls, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const block = (t, id) => t.els["pfv-in"].all((n) => n.tag === "section" && n.dataset.block === id)[0];
const ids = (t) => t.els["pfv-in"].all((n) => n.tag === "section" && n.dataset.block).map((n) => n.dataset.block);
// The rows of a read block as the user reads them: [key, value, extra lines].
const arows = (sec) => byCls(sec, "pfv-arow").map((r) => [texts(r, "pfv-ak")[0], texts(r, "pfv-aval")[0], texts(r, "lib-attn")]);
const show = async (over, name) => { const t = page(over); await t.box.pfvShow(name || "infra-prod"); await tick(); return t; };
const openEdit = async (over) => { const t = await show(over); assert.strictEqual(t.box.pfvOpenBlock("library"), true); return t; };
const ents = (t) => byCls(block(t, "library"), "lib-ent");
const entOf = (t, name) => ents(t).find((e) => texts(e, "pfv-nm")[0] === name);
const tickOf = (e) => e.all((n) => n.tag === "input" && n.type === "checkbox")[0];
const toggle = (e, on) => { const cb = tickOf(e); cb.checked = on; cb.onchange(); };

// --- D3a: the read view ------------------------------------------------------------------------------------------------

test("D3a: the Library block follows Access with MCP and Skills rows and the amber count", async () => {
  const t = await show();
  assert.deepStrictEqual(ids(t), ["folder", "access", "library", "login", "more"]);
  const sec = block(t, "library");
  assert.deepStrictEqual(labelNames(sec), ["Library"]);
  assert.deepStrictEqual(arows(sec), [
    ["MCP", "grafana, sentry, docs-kb", ["2 need attention"]],
    ["Skills", "pre-flight, terraform-review", []],
  ]);
  // The count is a p.lib-attn inside the MCP row's value, the amber line.
  assert.strictEqual(byCls(sec, "lib-attn")[0].tag, "p");
  const edit = byCls(sec, "pfv-act")[0].children.find((n) => n.tag === "button");
  assert.strictEqual(edit.className, "btn btn-ghost btn-sm");
  assert.strictEqual(edit.textContent, "Edit");
  assert.strictEqual(edit.getAttribute("aria-label"), "Edit library");
});

test("D3a: one problem says '1 needs attention', none says nothing", async () => {
  let t = await show({ docs: { "infra-prod": doc({ library: PICKS.filter((p) => p.name !== "sentry") }) } });
  assert.deepStrictEqual(arows(block(t, "library"))[0], ["MCP", "grafana, docs-kb", ["1 needs attention"]]);
  t = await show({ docs: { "infra-prod": doc({ library: [{ kind: "mcp", name: "grafana" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "grafana", []]]);
});

test("D3a: nothing on says 'Nothing turned on' (Q2, R11), from one named constant", async () => {
  const t = await show({ docs: { "infra-prod": doc({ library: undefined }) } });
  const sec = block(t, "library");
  assert.deepStrictEqual(texts(sec, "pfv-main"), ["Nothing turned on"]);
  assert.strictEqual(byCls(sec, "pfv-arow").length, 0);
  assert.strictEqual(t.run("PFV_LIB_NOTHING_ON"), "Nothing turned on");
});

test("a config.json project shows its picks with no Edit", async () => {
  const cfg = await show({ profiles: [row({ editable: false, source: "config" })] });
  const sec = block(cfg, "library");
  assert.ok(sec, "a read-only project still lists what is on");
  assert.strictEqual(byCls(sec, "pfv-act")[0].children.filter((n) => n.tag === "button").length, 0);
});

test("the library is fetched once when the Library tab never loaded it, and the page redraws with the answer", async () => {
  const t = page();
  await t.box.pfvShow("infra-prod");
  assert.deepStrictEqual(t.box.libGets, ["/api/library"], "asked once, on the first draw");
  // The answer has not landed in the first draw: the names are there, the count (which needs the entries) is not.
  await tick();
  assert.deepStrictEqual(arows(block(t, "library"))[0], ["MCP", "grafana, sentry, docs-kb", ["2 need attention"]]);
  await t.box.pfvShow("infra-prod");
  t.box.pfvRender();
  await tick();
  assert.strictEqual(t.box.libGets.length, 1, "cached: not asked again");
});

test("a library that loaded empty is cached like any other: a draw does not ask again; opening the editor still does", async () => {
  const t = page({ libEntries: [] });
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.strictEqual(t.box.libGets.length, 1, "asked once, on the first draw");
  t.box.pfvRender();
  await t.box.pfvShow("infra-prod");
  await tick();
  await tick();
  assert.strictEqual(t.box.libGets.length, 1, "an empty answer is an answer: not asked on every draw");
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  assert.strictEqual(t.box.libGets.length, 2, "opening the editor always asks");
});

test("the Library tab's entries are used when it has loaded them: no second fetch", async () => {
  const t = page();
  t.run("libState = { entries: " + JSON.stringify(ENTRIES) + ", host: null }");
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.strictEqual(t.box.libGets.length, 0);
  assert.deepStrictEqual(arows(block(t, "library"))[0], ["MCP", "grafana, sentry, docs-kb", ["2 need attention"]]);
});

test("a failed fetch leaves the page drawn and does not loop; opening the editor asks again", async () => {
  const t = page({ libFail: new Error("boom") });
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "grafana, sentry, docs-kb", []], ["Skills", "pre-flight, terraform-review", []]]);
  const tried = t.box.libGets.length;
  assert.ok(tried >= 1);
  t.box.pfvRender();
  await tick();
  await tick();
  assert.strictEqual(t.box.libGets.length, tried, "a draw does not ask again just after a failure");
  t.box.libFail = null;
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  assert.strictEqual(t.box.libGets.length, tried + 1, "the editor asks");
  assert.strictEqual(entOf(t, "sentry") !== undefined, true);
});

test("opening the Library editor asks for the library again, even with a list at hand", async () => {
  const t = await show();
  const n = t.box.libGets.length;
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  assert.strictEqual(t.box.libGets.length, n + 1);
});

test("a kept Library edit asks for the library again when it comes back, as opening the editor does", async () => {
  const t = await openEdit();
  await tick();
  toggle(entOf(t, "docs-kb"), false); // a change: the page keeps it when it is closed by force
  const n = t.box.libGets.length;
  assert.strictEqual(t.box.pageLeaveHook("force"), true);
  await t.box.pfvShow();
  await tick();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["library"], "the edit came back");
  assert.strictEqual(t.box.libGets.length, n + 1, "and the list was asked for again");
});

// --- D3b: the editor ------------------------------------------------------------------------------------------------

test("D3b: the form is the mock's: group labels, a tick per entry, descriptions, mono hosts, the script chip, the footer note", async () => {
  const t = await openEdit();
  const form = byCls(block(t, "library"), "pfv-form")[0];
  assert.deepStrictEqual(form.children.map((n) => n.className), ["lib-grp", "lib-list", "lib-grp", "lib-list"]);
  assert.deepStrictEqual(form.children.filter((n) => n.tag === "p").map((n) => n.textContent), ["MCP servers", "Skills"]);
  const [mcpList, skillList] = form.children.filter((n) => hasCls("lib-list")(n));
  assert.deepStrictEqual(mcpList.children.map((e) => texts(e, "pfv-nm")[0]), ["grafana", "sentry", "atlassian", "docs-kb"], "playwright is every box's: no tick");
  assert.deepStrictEqual(skillList.children.map((e) => texts(e, "pfv-nm")[0]), ["pre-flight", "terraform-review", "incident-notes"]);
  const state = (e) => ({ on: tickOf(e).checked, desc: texts(e, "pfv-check-d")[0], mono: texts(e, "pfv-mono"), chip: texts(e, "lib-chip") });
  assert.deepStrictEqual(ents(t).map(state), [
    { on: true, desc: "Dashboards, metrics and logs from your Grafana", mono: [], chip: [] },
    { on: true, desc: "Errors and issues from Sentry", mono: [], chip: [] },
    { on: false, desc: "Jira issues and Confluence pages", mono: [], chip: [] },
    { on: true, desc: "mcp.example-kb.com", mono: ["mcp.example-kb.com"], chip: [] },
    { on: true, desc: "Assess the risk of a production change before applying it", mono: [], chip: [] },
    { on: true, desc: "github.com/example-org/agent-skills", mono: ["github.com/example-org/agent-skills"], chip: [] },
    { on: false, desc: "github.com/example-org/agent-skills" + "runs 1 script", mono: ["github.com/example-org/agent-skills"], chip: ["runs 1 script"] },
  ]);
  // The chip wears the kit's amber word chip; the tick is a label.pfv-check with a checkbox; the name in span.pfv-nm.
  const chip = byCls(entOf(t, "incident-notes"), "lib-chip")[0];
  assert.deepStrictEqual(classesOf(chip), ["chip", "chip-needs", "lib-chip"]);
  assert.strictEqual(byCls(entOf(t, "grafana"), "pfv-check")[0].tag, "label");
  // The two amber lines, each with its link.
  const need = (e) => byCls(e, "lib-need").map((n) => [n.children.length ? n.textContent : "", n.all((x) => x.tag === "button").map((b) => b.textContent)]);
  assert.deepStrictEqual(need(entOf(t, "sentry")), [["Needs a Sentry token in this project. Add access", ["Add access"]]]);
  assert.deepStrictEqual(need(entOf(t, "docs-kb")), [["mcp.example-kb.com is not in this project's websites, so a box cannot reach it. Add to Websites", ["Add to Websites"]]]);
  assert.deepStrictEqual(need(entOf(t, "grafana")), []);
  assert.strictEqual(byCls(entOf(t, "sentry"), "lib-need")[0].tag, "span");
  assert.strictEqual(byCls(byCls(entOf(t, "sentry"), "lib-need")[0], "pfv-link")[0].tag, "button");
  // The footer says a change reaches new sessions only (Q11); the block's own Cancel/Save are the page's.
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-fnote"), ["A library change reaches new sessions only."]);
});

test("unticking sentry removes its amber line; ticking atlassian adds its own", async () => {
  const t = await openEdit();
  assert.strictEqual(byCls(entOf(t, "sentry"), "lib-need").length, 1);
  toggle(entOf(t, "sentry"), false);
  assert.strictEqual(byCls(entOf(t, "sentry"), "lib-need").length, 0, "a line belongs to a ticked entry");
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-st-dirty"), ["Unsaved changes"]);
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(texts(entOf(t, "atlassian"), "lib-need")[0], "Needs an Atlassian token in this project. Add access");
  assert.strictEqual(texts(entOf(t, "sentry"), "lib-need").length, 0, "sentry was unticked");
});

test("an untouched form is not 'changed', and untick then tick again is no change either", async () => {
  const t = await openEdit();
  assert.strictEqual(t.run("pfvAnyDirty()"), false);
  toggle(entOf(t, "grafana"), false);
  assert.strictEqual(t.run("pfvAnyDirty()"), true);
  toggle(entOf(t, "grafana"), true);
  assert.strictEqual(t.run("pfvAnyDirty()"), false, "the order of the picks is not a change");
});

// --- the links -------------------------------------------------------------------------------------------------------

test("Add to Websites calls pfvAllowHost with the project and the host; Add access opens the Access picker", async () => {
  const t = await openEdit();
  const allowed = [];
  const opened = [];
  t.box.pfvAllowHost = async (...a) => { allowed.push(a); return "added"; };
  t.box.pfvOpenAdd = (...a) => { opened.push(a); return true; };
  byText(entOf(t, "docs-kb"), "button", "Add to Websites")[0].onclick();
  byText(entOf(t, "sentry"), "button", "Add access")[0].onclick();
  assert.deepStrictEqual(allowed, [["infra-prod", "mcp.example-kb.com"]]);
  assert.deepStrictEqual(opened, [["access"]]);
});

test("Add access opens the token form on the entry", async () => {
  const form = { id: "sentry", provider: "sentry", label: "Sentry", group: "tokens", values: ["Auth token"], fields: [{ key: "region", label: "Region", kind: "select", options: [{ value: "us", label: "US" }] }] };
  const libEntries = ENTRIES.map((e) => (e.name === "sentry" ? Object.assign({}, e, { token_form: form }) : e));
  const t = await openEdit({ libEntries });
  const started = [];
  t.box.credTokenAdd = (group, start, opts) => { started.push({ group, start, opts }); };
  t.box.credFlowBusy = () => false;
  // Esc and the scrim end the flow through its own Cancel, which finds the flow by the identity of the opts it was started with.
  const cancelled = [];
  t.box.credFlowCancel = (opts) => { cancelled.push(opts); opts.onClose(); return true; };
  t.box.credFlowDrop = () => {};
  const tokenItem = () => byCls(block(t, "access"), "pfv-pick-list")[0].all((n) => n.tag === "button" && n.textContent.includes("New service token"))[0];
  byText(entOf(t, "sentry"), "button", "Add access")[0].onclick();
  assert.strictEqual(byCls(block(t, "access"), "pfv-pick-list").length, 1, "the Access picker is open");
  tokenItem().onclick();
  assert.strictEqual(started.length, 1);
  assert.strictEqual(started[0].opts.entry.name, "sentry");
  assert.deepStrictEqual(started[0].opts.entry.form, form, "the form is the entry's token_form");
  assert.strictEqual(typeof started[0].opts.onCreated, "function", "the drawer's own opts ride along");
  // The entry's start is used once: the next picker, opened from the block, starts where the tab does.
  t.box.pfvCloseDrawer();
  assert.strictEqual(cancelled.length, 1);
  assert.strictEqual(cancelled[0], started[0].opts, "Esc cancels the opts object the flow was started with, not a copy");
  t.box.pfvOpenPicker("access");
  tokenItem().onclick();
  assert.strictEqual(started.length, 2);
  assert.strictEqual(started[1].opts.entry, undefined);
});

test("Add access on an entry with no token_form leaves the picker's token item as it was", async () => {
  const t = await openEdit();
  const started = [];
  t.box.credTokenAdd = (group, start, opts) => { started.push(opts); };
  byText(entOf(t, "sentry"), "button", "Add access")[0].onclick();
  byCls(block(t, "access"), "pfv-pick-list")[0].all((n) => n.tag === "button" && n.textContent.includes("New service token"))[0].onclick();
  assert.strictEqual(started.length, 1);
  assert.strictEqual(started[0].entry, undefined);
});

test("with unsaved ticks both links are aria-disabled with the reason, and a click does nothing (Q10, R10)", async () => {
  const t = await openEdit();
  const allowed = [];
  const opened = [];
  t.box.pfvAllowHost = async (...a) => { allowed.push(a); return "added"; };
  t.box.pfvOpenAdd = (...a) => { opened.push(a); return true; };
  const live = (name, label) => byText(entOf(t, name), "button", label)[0];
  assert.strictEqual(live("sentry", "Add access").getAttribute("aria-disabled"), null, "a clean form: the links work");
  toggle(entOf(t, "atlassian"), true);
  for (const [name, label] of [["sentry", "Add access"], ["docs-kb", "Add to Websites"]]) {
    const b = live(name, label);
    assert.strictEqual(b.getAttribute("aria-disabled"), "true", label);
    assert.strictEqual(b.getAttribute("title"), "Save or discard the library change first", label);
    assert.strictEqual(b.disabled, false, "aria-disabled, never [disabled]: it keeps the keyboard and its title");
    b.onclick();
  }
  assert.deepStrictEqual([allowed, opened], [[], []]);
  assert.strictEqual(t.run("PFL_SAVE_FIRST"), "Save or discard the library change first");
  // Back to what was saved: the links work again.
  toggle(entOf(t, "atlassian"), false);
  assert.strictEqual(live("sentry", "Add access").getAttribute("aria-disabled"), null);
  assert.strictEqual(live("sentry", "Add access").getAttribute("title"), null);
});

test("after Save the links work: the real Add to Websites opens the Access block with the host in a new row", async () => {
  const t = await openEdit();
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  await tick();
  assert.strictEqual(t.box.puts.length, 1);
  // The block is closed; the read view says Atlassian is on, and with no token it needs attention now.
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  byText(entOf(t, "docs-kb"), "button", "Add to Websites")[0].onclick();
  await tick();
  assert.ok(t.run("pfvState.edits.access"), "Access is open");
  assert.ok(t.run("pfvState.edits.access.values").domains.some((d) => d.host === "mcp.example-kb.com"), "with the host as a new row");
});

// --- the save --------------------------------------------------------------------------------------------------------

test("merge writes the picks, keeping each pick's tokens, and Save sends them", async () => {
  const picks = [{ kind: "mcp", name: "grafana" }, { kind: "mcp", name: "sentry", tokens: ["sentry-a"] }, { kind: "skill", name: "pre-flight" }];
  const t = await openEdit({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a"], library: picks }) } });
  toggle(entOf(t, "atlassian"), true);
  toggle(entOf(t, "pre-flight"), false);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  // Saved in the one order the phone saves in (kind, then name), not the order of the ticks.
  assert.deepStrictEqual(t.box.puts[0].library, [
    { kind: "mcp", name: "atlassian" }, { kind: "mcp", name: "grafana" }, { kind: "mcp", name: "sentry", tokens: ["sentry-a"] },
  ]);
});

test("an unchanged Save keeps a program folder pick and a tool pick", async () => {
  const picks = [{ kind: "folder", name: "ops-bin" }, { kind: "mcp", name: "grafana" }, { kind: "tool", name: "opentofu" }];
  const t = await openEdit({ docs: { "infra-prod": doc({ library: picks }) } });
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, picks);
});

test("the desktop saves two picks ticked in reverse order in the phone's order, so the page saved last never changes which server wins a name", async () => {
  const t = await openEdit({ docs: { "infra-prod": doc({ library: undefined }) } });
  toggle(entOf(t, "sentry"), false);
  toggle(entOf(t, "grafana"), true);
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  const names = t.box.puts[0].library.map((p) => p.kind + "/" + p.name);
  assert.deepStrictEqual(names, ["mcp/atlassian", "mcp/grafana"], "ticked grafana first, saved atlassian first");
  // The phone's readForm and this save share one comparator, pfvSortPicks.
  const mixed = [{ kind: "skill", name: "b" }, { kind: "mcp", name: "z" }, { kind: "mcp", name: "a" }, { kind: "skill", name: "a" }];
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.run("pfvSortPicks(" + JSON.stringify(mixed) + ")"))).map((p) => p.kind + "/" + p.name), ["mcp/a", "mcp/z", "skill/a", "skill/b"]);
  assert.deepStrictEqual(mixed.map((p) => p.name), ["b", "z", "a", "a"], "the list it is given is not reordered");
  assert.ok(/pfvSortPicks\(pfLibPicks/.test(APP), "the phone's readForm sorts with it");
});

test("unticking everything removes the library key", async () => {
  const t = await openEdit();
  for (const e of ents(t)) if (tickOf(e).checked) toggle(e, false);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.ok(!("library" in t.box.puts[0]), JSON.stringify(t.box.puts[0]));
});

const STALE_PICKS = [{ kind: "mcp", name: "grafana" }, { kind: "mcp", name: "sentry", tokens: ["sentry-a"] }, { kind: "skill", name: "pre-flight" }];
const without = (name) => ENTRIES.filter((e) => e.name !== name);
// The token ticks under an entry: one row per token, [{name, on, disabled, line}].
const ticksOf = (e) => byCls(e, "lib-tokrow").map((r) => ({ name: texts(r, "pfv-mono")[0], on: tickOf(r).checked, disabled: tickOf(r).getAttribute("aria-disabled") === "true", line: texts(r, "lib-need")[0] || "", prod: texts(r, "chip-prod").length > 0, el: tickOf(r) }));
const tickRows = (e) => ticksOf(e).map((x) => [x.name, x.on]);
const setTick = (e, name, on) => { const cb = ticksOf(e).find((x) => x.name === name).el; cb.checked = on; cb.onchange(); };

test("a stale list at hand is replaced when the editor opens: the pick is an ordinary row and Save keeps it with its token", async () => {
  const t = page({ libEntries: ENTRIES, docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a"], library: STALE_PICKS }) } });
  // What the page knew before another browser added sentry: no sentry in its list.
  t.run("libState = { entries: " + JSON.stringify(without("sentry")) + ", host: null }");
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), []);
  assert.strictEqual(ticksOf(entOf(t, "sentry")).length, 0, "one token and a choice of it: no ticks");
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "atlassian" }].concat(STALE_PICKS), "saved in kind and name order");
});

test("a pick whose entry the library lacks is drawn ticked with 'Not in the library.'; Save keeps it; unticking removes it", async () => {
  const t = await openEdit({ libEntries: without("sentry"), docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a"], library: STALE_PICKS }) } });
  await tick();
  const e = entOf(t, "sentry");
  assert.ok(e, "a row for it");
  assert.strictEqual(tickOf(e).checked, true);
  assert.deepStrictEqual(texts(e, "lib-need"), ["Not in the library."]);
  assert.strictEqual(e.all((n) => n.tag === "button").length, 0, "no link: nothing to add");
  assert.strictEqual(t.run("PFL_NOT_IN_LIBRARY"), "Not in the library.");
  // Untouched, a save of another change keeps the pick and its token.
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "atlassian" }].concat(STALE_PICKS), "saved in kind and name order");
  // Unticking it takes it away (a fresh editor on the saved project).
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  toggle(entOf(t, "sentry"), false);
  assert.strictEqual(entOf(t, "sentry"), undefined, "the row goes");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[1].library.map((p) => p.name), ["atlassian", "grafana", "pre-flight"]);
});

test("a skill the library lacks is drawn under Skills the same way", async () => {
  const t = await openEdit({ libEntries: without("terraform-review") });
  await tick();
  assert.deepStrictEqual(texts(entOf(t, "terraform-review"), "lib-need"), ["Not in the library."]);
  assert.strictEqual(byCls(block(t, "library"), "lib-grp").length, 2);
});

test("when the library cannot be read, every stored pick is still in the PUT after a tick and Save", async () => {
  const t = page({ libFail: new Error("boom") });
  t.run("libState = { entries: " + JSON.stringify(without("docs-kb")) + ", host: null }");
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  // The old list is kept: atlassian can be ticked, and docs-kb (not in that list) is drawn as a pick to untick, not lost.
  toggle(entOf(t, "atlassian"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [
    { kind: "mcp", name: "atlassian" }, { kind: "mcp", name: "docs-kb" }, { kind: "mcp", name: "grafana" }, { kind: "mcp", name: "sentry" },
    { kind: "skill", name: "pre-flight" }, { kind: "skill", name: "terraform-review" },
  ]);
});

test("with no list at all the editor says why: 'Could not load the library: <error>', not Loading forever", async () => {
  const t = page({ libFail: new Error("boom") });
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  await tick();
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-ferr"), ["Could not load the library: boom"]);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-hint"), []);
  assert.strictEqual(t.run("pfvState.edits.library.values.picks.length"), PICKS.length);
});

test("saving another block keeps the library as stored", async () => {
  const t = await show();
  const out = t.box.pfvMergeBlock(t.run("pfvState.doc"), "login", { account: "" });
  assert.deepStrictEqual(out.library, PICKS);
});

test("a refusal naming library[1] belongs to the Library block", async () => {
  const t = await show();
  assert.strictEqual(t.box.pfvBlockForField("library[1]"), "library");
  assert.strictEqual(t.box.pfvBlockForField("library"), "library");
});

// --- the token choice (#448: ticks) ---------------------------------------------------------------------------------------

const TWO = () => ({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a", "sentry-b"], library: [{ kind: "mcp", name: "sentry" }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a", "sentry-b"] })] });

test("ticks show under a ticked entry with two bound tokens, labelled Tokens", async () => {
  const t = await openEdit(TWO());
  const e = entOf(t, "sentry");
  assert.deepStrictEqual(tickRows(e), [["sentry-a", false], ["sentry-b", false]], "never ticked by itself");
  assert.strictEqual(e.all((n) => n.tag === "select").length, 0, "no select any more");
  assert.deepStrictEqual(texts(e, "lib-tok-l"), ["Tokens"]);
  assert.deepStrictEqual(texts(e, "lib-need"), ["This project has more than one Sentry token. Choose which ones it uses."]);
  assert.strictEqual(e.all((n) => n.tag === "button").length, 0, "the ticks are the fix: no link");
  assert.strictEqual(byCls(e, "lib-tok-list")[0].getAttribute("role"), "group");
  assert.strictEqual(t.run("LIB_TOKEN_LABEL"), "Tokens");
  // An unticked entry draws none.
  toggle(e, false);
  assert.strictEqual(ticksOf(entOf(t, "sentry")).length, 0);
});

test("no ticks with one bound token and no choice", async () => {
  const one = await openEdit();
  assert.strictEqual(ticksOf(entOf(one, "sentry")).length, 0, "no sentry token bound: a line, no ticks");
  assert.strictEqual(ticksOf(entOf(one, "grafana")).length, 0, "one grafana token: nothing to choose");
  const t = await openEdit({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a"], library: [{ kind: "mcp", name: "sentry" }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a"] })] });
  assert.strictEqual(ticksOf(entOf(t, "sentry")).length, 0, "one bound, none saved: it is used, nothing to choose");
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), []);
});

test("ticking two saves tokens in candidate order", async () => {
  const t = await openEdit(TWO());
  setTick(entOf(t, "sentry"), "sentry-b", true);
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", false], ["sentry-b", true]]);
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), [], "one is chosen: the problem is gone");
  setTick(entOf(t, "sentry"), "sentry-a", true);
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", true], ["sentry-b", true]]);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "sentry", tokens: ["sentry-a", "sentry-b"] }], "candidate order, not the order of the clicks");
});

test("unticking every token of a stdio pick saves no tokens key", async () => {
  const t = await openEdit({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a", "sentry-b"], library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-a"] }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a", "sentry-b"] })] });
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", true], ["sentry-b", false]]);
  assert.deepStrictEqual(ticksOf(entOf(t, "sentry")).map((x) => x.disabled), [false, false], "a stdio entry may end with none: it is then the choose state");
  setTick(entOf(t, "sentry"), "sentry-a", false);
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), ["This project has more than one Sentry token. Choose which ones it uses."]);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "sentry" }]);
});

test("a saved choice survives an unrelated change, and the ticks are not drawn for an unticked entry", async () => {
  const t = await openEdit({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a", "sentry-b"], library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-a"] }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a", "sentry-b"] })] });
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", true], ["sentry-b", false]]);
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), []);
  toggle(entOf(t, "atlassian"), true);
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", true], ["sentry-b", false]], "still there after another tick");
  toggle(entOf(t, "sentry"), false);
  assert.strictEqual(ticksOf(entOf(t, "sentry")).length, 0);
  toggle(entOf(t, "sentry"), true);
  assert.deepStrictEqual(tickRows(entOf(t, "sentry")), [["sentry-a", false], ["sentry-b", false]], "a tick is a new pick: it starts with no choice");
  toggle(entOf(t, "sentry"), false);
  toggle(entOf(t, "sentry"), true);
  setTick(entOf(t, "sentry"), "sentry-a", true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library.filter((p) => p.name === "sentry"), [{ kind: "mcp", name: "sentry", tokens: ["sentry-a"] }]);
});

test("a saved choice is not shared with the editor's copy: ticking after a save leaves the saved doc alone", async () => {
  const t = await openEdit({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a", "sentry-b"], library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-a"] }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a", "sentry-b"] })] });
  setTick(entOf(t, "sentry"), "sentry-b", true);
  assert.deepStrictEqual(t.box.docs["infra-prod"].library, [{ kind: "mcp", name: "sentry", tokens: ["sentry-a"] }], "nothing saved yet");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "sentry", tokens: ["sentry-a", "sentry-b"] }]);
});

test("the PROD chip shows on a token the meta marks prod, in the kit's chip class", async () => {
  const meta = META_TOKENS.map((m) => (m.name === "sentry-a" ? Object.assign({}, m, { prod: true }) : m));
  const t = await openEdit(Object.assign(TWO(), { stEntries: meta }));
  assert.deepStrictEqual(ticksOf(entOf(t, "sentry")).map((x) => [x.name, x.prod]), [["sentry-a", true], ["sentry-b", false]]);
  const chip = byCls(entOf(t, "sentry"), "chip-prod")[0];
  assert.strictEqual(chip.textContent, "PROD");
  assert.ok(classesOf(chip).includes("chip"));
});

test("the read view counts a project with two sentry tokens and no choice as needing attention", async () => {
  const t = await show(TWO());
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "sentry", ["1 needs attention"]]]);
  const chosen = await show({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a", "sentry-b"], library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-b"] }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a", "sentry-b"] })] });
  assert.deepStrictEqual(arows(block(chosen, "library")), [["MCP", "sentry: sentry-b", []]]);
});

test("the read view lists sentry: sentry-prod (PROD), sentry-staging", async () => {
  const meta = [
    { name: "grafana", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] },
    { name: "sentry-prod", provider: "sentry", label: "Sentry", prod: true, hosts: [{ host: "sentry.io", port: 443 }] },
    { name: "sentry-staging", provider: "sentry", label: "Sentry", hosts: [{ host: "sentry.io", port: 443 }] },
  ];
  const tokens = ["grafana", "sentry-prod", "sentry-staging"];
  const t = await show({ stEntries: meta, docs: { "infra-prod": doc({ tokens, library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-prod", "sentry-staging"] }] }) }, profiles: [row({ tokens })] });
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "sentry: sentry-prod (PROD), sentry-staging", []]]);
  // Two picks: told apart by a semicolon, since the token names have commas of their own; a pick with no tokens is its name.
  const two = await show({ stEntries: meta, docs: { "infra-prod": doc({ tokens, library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-prod", "sentry-staging"] }, { kind: "mcp", name: "grafana" }] }) }, profiles: [row({ tokens })] });
  assert.deepStrictEqual(arows(block(two, "library"))[0].slice(0, 2), ["MCP", "sentry: sentry-prod (PROD), sentry-staging; grafana"]);
});

// --- the page's scripts ----------------------------------------------------------------------------------------------

test("index.html loads pfv-library.js after pfv-advanced.js and after the Library's model", () => {
  const html = read("index.html");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("pfv-library.js") > at("pfv-advanced.js") && at("pfv-advanced.js") > 0);
  assert.ok(at("pfv-library.js") > at("librarymodel.js") && at("librarymodel.js") > 0);
});

test("the Library editor registers once, through the seam", async () => {
  const t = page();
  assert.throws(() => t.box.pfvRegisterEditor("library", {}), /registered twice: library/);
  assert.strictEqual(t.run("PFV_EDIT_LABEL.library"), "Edit library");
  assert.strictEqual(t.run("PFE_FIELD_BLOCK.get('library')"), "library");
});

test("every top-level name in pfv-library.js is unique across the page scripts", () => {
  const names = (s) => [...s.matchAll(/^(?:async\s+)?(?:function\s*\*?\s+|const\s+|let\s+|var\s+|class\s+)([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]);
  const mine = names(read("pfv-library.js"));
  assert.ok(mine.length > 5);
  for (const n of mine) assert.ok(/^(pfl|PFL_)/.test(n), n + " starts with pfl/PFL_");
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js") && x !== "pfv-library.js")) {
    const clash = names(read(f)).filter((n) => mine.includes(n));
    assert.deepStrictEqual(clash, [], f + " declares a name pfv-library.js declares");
  }
});

test("desktop.css styles the block under #pfv, inside the desktop media block", () => {
  const css = read("desktop.css");
  const media = css.indexOf("@media (min-width: 701px)");
  const P = "#page-host > #settings-modal.as-page #pfv ";
  for (const sel of [".lib-grp", ".lib-list", ".lib-ent", ".lib-need", ".lib-attn", ".lib-chip"]) {
    const at = css.indexOf(P + sel);
    assert.ok(at > media, sel + " is a desktop rule scoped under #pfv");
  }
  assert.match(css, /#pfv \.lib-need \{[^}]*color: var\(--amber\)/);
  assert.match(css, /#pfv \.lib-attn \{[^}]*color: var\(--amber\)/);
});

// --- the model on its own (node, with require: pfvDep falls back to librarymodel.js) ---------------------------------------

test("pfvReadView: the block needs the library input; a box project's rows and count are data", () => {
  const { pfvReadView } = require("../static/profileview.js");
  const input = (over) => Object.assign({ view: row(), doc: doc(), library: { entries: ENTRIES, tokens: META_TOKENS } }, over);
  const lib = pfvReadView(input()).blocks.find((b) => b.id === "library");
  assert.deepStrictEqual(pfvReadView(input()).blocks.map((b) => b.id), ["folder", "access", "library", "login", "more"]);
  assert.deepStrictEqual(lib.rows, [{ kind: "MCP", line: "grafana, sentry, docs-kb", attn: "2 need attention" }, { kind: "Skills", line: "pre-flight, terraform-review", attn: "" }]);
  assert.strictEqual(lib.edit, true);
  assert.deepStrictEqual(pfvReadView(input({ library: undefined })).blocks.map((b) => b.id), ["folder", "access", "login", "more"]);
  // Entries not known yet: the names are there and nothing is counted.
  assert.strictEqual(pfvReadView(input({ library: { entries: [], tokens: [] } })).blocks.find((b) => b.id === "library").rows[0].attn, "");
});

// --- Host (#485): the block opens and saves; the list never changes with the tier -----------------------------------------

const RISK = "On Host nothing contains a skill: what it makes the agent run, runs as you.";
// grafana carries a token choice: the thing a tier move must not lose.
const HOST_PICKS = [{ kind: "mcp", name: "grafana", tokens: ["grafana"] }, { kind: "skill", name: "pre-flight" }];
const hostDocOf = (over) => doc(Object.assign({ runtime: "host", tokens: undefined, library: HOST_PICKS.map((p) => Object.assign({}, p)) }, over));
const hostPage = (over) => Object.assign({ profiles: [row({ runtime: "host", tokens: [], library: HOST_PICKS })], docs: { "infra-prod": hostDocOf() } }, over);
const off = (t, name) => tickOf(entOf(t, name)).getAttribute("aria-disabled") === "true";
// press: what a click does to a checkbox: the box toggles whatever aria-disabled says, then change fires.
const press = (t, name) => { const cb = tickOf(entOf(t, name)); cb.checked = !cb.checked; cb.onchange(); };
const plain = (v) => JSON.parse(JSON.stringify(v));

test("switching to Host: no pick is listed as removed, and Box to Host and back returns the same list, tokens included", () => {
  const { pfvHostRemovals, pfvToHost, pfvMergeBlock, pfvDuplicateDoc } = require("../static/profileedit.js");
  const picks = [{ kind: "mcp", name: "grafana", tokens: ["grafana"] }, { kind: "skill", name: "pre-flight" }, { kind: "plugin", name: "deploy-tools" },
    { kind: "folder", name: "scripts" }, { kind: "tool", name: "jq" }];
  const d = doc({ tokens: ["grafana"], library: plain(picks) });
  assert.deepStrictEqual(pfvHostRemovals(d), [{ kind: "Tokens", names: ["grafana"] }]);
  const host = pfvToHost(d);
  assert.deepStrictEqual([host.runtime, host.tokens, host.library], ["host", undefined, picks]);
  const back = pfvMergeBlock(host, "runs", { tier: "box", boxAvailable: true });
  assert.deepStrictEqual([back.runtime, back.library], ["box", picks]);
  assert.deepStrictEqual(pfvDuplicateDoc(host, "copy", { tier: "host" }).library, picks);
});

test("the page's own switch: Box to Host and back through the Folder block saves the same list, tokens included", async () => {
  const t = await show({ docs: { "infra-prod": doc({ library: plain(HOST_PICKS) }) } });
  const move = async (tier) => {
    assert.strictEqual(t.box.pfvOpenBlock("folder"), true);
    t.run('pfvState.edits.folder.values.tier = "' + tier + '"');
    // The folder field shows the folder it holds (pfwFolderCheck); this fake page's input starts with no value of its own.
    t.run("pfvState.edits.folder.ui.folderInput.value = pfvState.edits.folder.values.folder");
    assert.strictEqual(await t.box.pfvSaveBlock("folder"), true);
    await tick();
  };
  await move("host");
  await move("box");
  assert.deepStrictEqual(t.box.puts.map((p) => p.runtime), ["host", "box"]);
  for (const p of t.box.puts) assert.deepStrictEqual(p.library, HOST_PICKS);
});

test("Host read view: the risk line is there with nothing to click, box kinds say box sessions only, and there is an Edit", async () => {
  const t = await show(hostPage());
  const sec = block(t, "library");
  assert.deepStrictEqual(texts(sec, "lib-risk"), [RISK]);
  assert.deepStrictEqual(byCls(sec, "pfv-arow").map((r) => [texts(r, "pfv-ak")[0], texts(r, "pfv-aval")[0], texts(r, "lib-only")]),
    [["MCP", "grafana: grafana", ["box sessions only"]], ["Skills", "pre-flight", []]]);
  assert.strictEqual(byCls(sec, "pfv-act")[0].children.filter((n) => n.tag === "button").length, 1);
  const empty = await show(hostPage({ docs: { "infra-prod": hostDocOf({ library: undefined }) } }));
  assert.deepStrictEqual([texts(block(empty, "library"), "lib-risk"), texts(block(empty, "library"), "pfv-main")], [[RISK], ["Nothing turned on"]]);
});

test("Host editor: skills can be ticked, the other kinds are grouped box sessions only and cannot be newly ticked", async () => {
  const t = await openEdit(hostPage());
  const sec = block(t, "library");
  assert.deepStrictEqual(texts(sec, "lib-risk"), [RISK]);
  assert.deepStrictEqual(texts(sec, "lib-grp"), ["MCP servers (box sessions only)", "Skills", "Plugins (box sessions only)",
    "Program folders (box sessions only)", "Tools (box sessions only)"].filter((h) => texts(sec, "lib-grp").includes(h)));
  assert.deepStrictEqual(texts(sec, "lib-grp").slice(0, 2), ["MCP servers (box sessions only)", "Skills"]);
  assert.strictEqual(off(t, "terraform-review"), false);
  assert.strictEqual(off(t, "incident-notes"), false);
  assert.strictEqual(off(t, "sentry"), true);
  assert.strictEqual(off(t, "atlassian"), true);
  assert.strictEqual(tickOf(entOf(t, "sentry")).getAttribute("title"), "Box sessions only");
  press(t, "sentry");
  assert.strictEqual(tickOf(entOf(t, "sentry")).checked, false, "a press puts the box back");
  assert.strictEqual(t.run('pfvEditDirty(pfvState.edits.library)'), false);
  // One already on stays on, is shown as on and can be unticked; it shows no problem line and no token ticks, as nothing of it loads here.
  assert.strictEqual(tickOf(entOf(t, "grafana")).checked, true);
  assert.strictEqual(off(t, "grafana"), false);
  assert.deepStrictEqual([texts(entOf(t, "grafana"), "lib-need"), byCls(entOf(t, "grafana"), "lib-tok").length], [[], 0]);
});

test("Host editor: a skill ticked keeps the project on Host, and the box picks are saved unchanged", async () => {
  const t = await openEdit(hostPage());
  press(t, "terraform-review");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.deepStrictEqual(t.box.puts[0].library, HOST_PICKS.concat([{ kind: "skill", name: "terraform-review" }]));
});

test("Host editor: a stored box pick can be unticked and ticked again with its tokens; unticked and saved it is gone", async () => {
  const t = await openEdit(hostPage());
  press(t, "grafana");
  assert.strictEqual(off(t, "grafana"), false, "it was on: it can go back on");
  press(t, "grafana");
  assert.strictEqual(t.run('pfvEditDirty(pfvState.edits.library)'), false, "the same list, tokens included");
  press(t, "grafana");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "skill", name: "pre-flight" }]);
});

test("Host editor: the new-box line is not said, since a Host session mounts nothing", async () => {
  const t = await openEdit(hostPage({ libEntries: ENTRIES.concat([{ name: "scripts", kind: "folder", path: "/srv/scripts", programs: 1, source: { type: "folder" } }]),
    docs: { "infra-prod": hostDocOf({ library: [{ kind: "folder", name: "scripts" }] }) } }));
  press(t, "scripts");
  assert.strictEqual(t.run('pfvBoxNote(pfvState.edits.library, pfvEditCtx())'), "A library change reaches new sessions only.");
});

test("a project that names no tier follows the instance default: on a host default it is a Host block, and a skill keeps it there", async () => {
  const t = await openEdit(hostPage({ docs: { "infra-prod": hostDocOf({ runtime: undefined }) } }));
  assert.deepStrictEqual(texts(block(t, "library"), "lib-risk"), [RISK]);
  press(t, "terraform-review");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.strictEqual(t.box.puts[0].runtime, "host");
});

test("a box project's block has no risk line, and nothing of it is off", async () => {
  const t = await openEdit();
  assert.deepStrictEqual(texts(block(t, "library"), "lib-risk"), []);
  assert.deepStrictEqual(texts(block(t, "library"), "lib-grp"), ["MCP servers", "Skills"]);
  assert.strictEqual(off(t, "atlassian"), false);
});

test("Choose tokens on a project that is on Host opens the Library block", async () => {
  const t = await show(hostPage());
  assert.strictEqual(await t.box.pfvOpenLibrary("infra-prod"), "opened");
  assert.ok(t.run('pfvState.edits.library'), "the form is open");
});

test("the editor says 'Loading the library…' while the first answer is out", async () => {
  let release;
  const t = page({ api: async (p) => { if (p === "/api/library") { await new Promise((r) => { release = r; }); return { entries: ENTRIES, host: null }; } if (/kept$/.test(p)) return { stores: [] }; if (/branches$/.test(p)) return { repo: "/r", base: "main", branches: [], on_base: [] }; if (/^\/api\/profiles\/infra-prod$/.test(p)) return doc(); return null; } });
  await t.box.pfvShow("infra-prod");
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-hint"), ["Loading the library…"]);
  release();
  await tick();
  await tick();
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-hint"), []);
  assert.strictEqual(ents(t).length, 7);
});

test("D3a: a pick the library lacks counts as needing attention and its name still shows", async () => {
  const lacks = (name) => ENTRIES.filter((e) => e.name !== name);
  // grafana ok, sentry needs a token (1), docs-kb missing from the library (2).
  let t = await show({ libEntries: lacks("docs-kb") });
  assert.deepStrictEqual(arows(block(t, "library"))[0], ["MCP", "grafana, sentry, docs-kb", ["2 need attention"]]);
  // Only grafana left: one missing MCP pick.
  t = await show({ libEntries: lacks("grafana"), docs: { "infra-prod": doc({ library: [{ kind: "mcp", name: "grafana" }, { kind: "skill", name: "pre-flight" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "grafana", ["1 needs attention"]], ["Skills", "pre-flight", []]]);
  // A missing skill counts too, under the Skills row when no MCP server is on.
  t = await show({ libEntries: lacks("pre-flight"), docs: { "infra-prod": doc({ library: [{ kind: "skill", name: "pre-flight" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["Skills", "pre-flight", ["1 needs attention"]]]);
  // The library not read yet: nothing is counted.
  t = page({ libFail: new Error("boom"), docs: { "infra-prod": doc({ library: [{ kind: "skill", name: "pre-flight" }] }) } });
  await t.box.pfvShow("infra-prod");
  await tick();
  assert.deepStrictEqual(arows(block(t, "library")), [["Skills", "pre-flight", []]]);
});

test("a stale saved token is listed ticked with its line", async () => {
  const withDoc = (tokens, saved) => ({ docs: { "infra-prod": doc({ tokens, library: [{ kind: "mcp", name: "sentry", tokens: saved }] }) }, profiles: [row({ tokens })] });
  // One sentry token bound, the saved choice is another: the group shows (to choose again), the stale one ticked with its line, the bound one not.
  const t = await openEdit(withDoc(["grafana", "sentry-a"], ["sentry-gone"]));
  let e = entOf(t, "sentry");
  assert.deepStrictEqual(tickRows(e), [["sentry-a", false], ["sentry-gone", true]], "candidates first, then the stale saved names");
  assert.deepStrictEqual(ticksOf(e).map((x) => x.line), ["", "sentry-gone: no longer in this project"]);
  assert.deepStrictEqual(texts(e, "lib-need"), ["Choose the Sentry token it uses.", "sentry-gone: no longer in this project"], "the choose line (as Go's token_choice), then the stale line by its tick, once");
  assert.strictEqual(e.all((n) => n.tag === "button").length, 0);
  // Unticking it ends the problem; ticking the bound one chooses it.
  setTick(e, "sentry-gone", false);
  assert.deepStrictEqual(texts(entOf(t, "sentry"), "lib-need"), [], "nothing saved and one bound: it is used");
  assert.strictEqual(ticksOf(entOf(t, "sentry")).length, 0, "one candidate and nothing stale: the group goes");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "sentry" }]);
  // Two bound, a stale choice: the choose line and the stale line.
  const two = await openEdit(withDoc(["grafana", "sentry-a", "sentry-b"], ["sentry-gone"]));
  assert.deepStrictEqual(texts(entOf(two, "sentry"), "lib-need"), ["This project has more than one Sentry token. Choose which ones it uses.", "sentry-gone: no longer in this project"]);
  assert.deepStrictEqual(tickRows(entOf(two, "sentry")), [["sentry-a", false], ["sentry-b", false], ["sentry-gone", true]]);
  // None bound: Add access, and the stale one still listed so it can be unticked.
  const none = await openEdit(withDoc(["grafana"], ["sentry-gone"]));
  assert.deepStrictEqual(texts(entOf(none, "sentry"), "lib-need"), ["Needs a Sentry token in this project. Add access", "sentry-gone: no longer in this project"]);
  assert.deepStrictEqual(tickRows(entOf(none, "sentry")), [["sentry-gone", true]]);
  // One bound and a valid saved choice: nothing to choose.
  const ok = await openEdit(withDoc(["grafana", "sentry-a"], ["sentry-a"]));
  assert.strictEqual(ticksOf(entOf(ok, "sentry")).length, 0);
  // Partly stale: the valid one stays ticked, in the order drawn.
  const part = await openEdit(withDoc(["grafana", "sentry-a", "sentry-b"], ["sentry-gone", "sentry-b"]));
  assert.deepStrictEqual(tickRows(entOf(part, "sentry")), [["sentry-a", false], ["sentry-b", true], ["sentry-gone", true]]);
  assert.deepStrictEqual(texts(entOf(part, "sentry"), "lib-need"), ["sentry-gone: no longer in this project"]);
  setTick(entOf(part, "sentry"), "sentry-a", true);
  assert.strictEqual(await part.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(part.box.puts[0].library, [{ kind: "mcp", name: "sentry", tokens: ["sentry-a", "sentry-b", "sentry-gone"] }], "the stale name is kept until the user unticks it");
});

test("the read view counts a pick with a stale token choice as needing attention", async () => {
  const t = await show({ docs: { "infra-prod": doc({ tokens: ["grafana", "sentry-a"], library: [{ kind: "mcp", name: "sentry", tokens: ["sentry-gone"] }] }) }, profiles: [row({ tokens: ["grafana", "sentry-a"] })] });
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "sentry: sentry-gone", ["1 needs attention"]]]);
});

// --- 1b: an entry that needs a token ------------------------------------------------------------

const BEARER = (name, host, token) => ({ name, kind: "mcp", origin: "added", auth: "bearer", token, source: { type: "url", url: "https://" + host + "/mcp", host }, version: {}, scripts: 0, extra: [], on_in: [] });
const BEARER_ENTRIES = ENTRIES.concat([BEARER("tracker", "mcp.tracker.example.com", "tracker"), BEARER("docs-search", "docs.example.com", "docs-key")]);
const BEARER_TOKENS = META_TOKENS.concat([{ name: "tracker", hosts: [{ host: "mcp.tracker.example.com", port: 443 }] }]);
const bearerOver = (picks, over) => Object.assign({ libEntries: BEARER_ENTRIES, stEntries: BEARER_TOKENS, docs: { "infra-prod": doc({ library: picks }) } }, over || {});

test("B2 line in the editor: 'Add a token for <host> in ' then one Credentials link, which opens Credentials at the tokens", async () => {
  const seen = [];
  const t = await openEdit(bearerOver([{ kind: "mcp", name: "docs-search" }, { kind: "mcp", name: "tracker" }], { openSettings: (tab, group) => seen.push([tab, group]) }));
  const line = byCls(entOf(t, "docs-search"), "lib-need")[0];
  assert.strictEqual(line.textContent, "Add the token docs-key for docs.example.com in Credentials", "its own token is gone: named; the link word is not drawn twice");
  const links = line.all((n) => n.tag === "button");
  assert.deepStrictEqual(links.map((b) => b.textContent), ["Credentials"]);
  assert.strictEqual(links[0].className.split(/\s+/).includes("pfv-link"), true);
  // An unsaved tick does not hold this link: the page asks before it leaves (openSettings), unlike Access' links.
  toggle(entOf(t, "tracker"), false);
  toggle(entOf(t, "tracker"), true);
  toggle(entOf(t, "atlassian"), true);
  const again = byCls(entOf(t, "docs-search"), "lib-need")[0].all((n) => n.tag === "button")[0];
  assert.notStrictEqual(again.getAttribute("aria-disabled"), "true");
  again.onclick();
  assert.deepStrictEqual(seen, [["creds", "tokens"]]);
  // The entry whose token is there has no line.
  assert.deepStrictEqual(texts(entOf(t, "tracker"), "lib-need"), []);
});

test("#445 line in the editor: a token that exists but does not list the host keeps 'Add a token for <host> in Credentials'; a renamed token is a gone one", async () => {
  const lineOf = async (tokens) => byCls(entOf(await openEdit(bearerOver([{ kind: "mcp", name: "docs-search" }], { stEntries: tokens })), "docs-search"), "lib-need")[0];
  const unlisted = await lineOf(BEARER_TOKENS.concat([{ name: "docs-key", hosts: [{ host: "other.example.com", port: 443 }] }]));
  assert.strictEqual(unlisted.textContent, "Add a token for docs.example.com in Credentials");
  assert.deepStrictEqual(unlisted.all((n) => n.tag === "button").map((b) => b.textContent), ["Credentials"]);
  const renamed = await lineOf(BEARER_TOKENS.concat([{ name: "docs-key-2", hosts: [{ host: "docs.example.com", port: 443 }] }]));
  assert.strictEqual(renamed.textContent, "Add the token docs-key for docs.example.com in Credentials");
  assert.deepStrictEqual(renamed.all((n) => n.tag === "button").map((b) => b.textContent), ["Credentials"], "one link, the word Credentials, once");
});

test("B3: the Websites row draws '<host> through CuliBox' as its own line, the host in the mono span, after the row's line", async () => {
  const t = await show(bearerOver([{ kind: "mcp", name: "grafana" }, { kind: "mcp", name: "tracker" }]));
  const access = block(t, "access");
  const web = byCls(access, "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Websites");
  const vals = byCls(web, "pfv-aval");
  assert.deepStrictEqual(vals.map((p) => p.textContent), ["the built-in list", "mcp.tracker.example.com through CuliBox"]);
  assert.deepStrictEqual(texts(vals[1], "pfv-mono"), ["mcp.tracker.example.com"]);
  assert.strictEqual(vals[1].tag, "p");
});

// --- #448: a bearer entry's ticks --------------------------------------------------------------------------------------------

const KB_TOKENS = BEARER_TOKENS.concat([
  { name: "tracker-b", hosts: [{ host: "MCP.tracker.example.com.", port: 0 }] },
  { name: "tracker-8443", hosts: [{ host: "mcp.tracker.example.com", port: 8443 }] },
  { name: "tracker-private", prod: true, hosts: [{ host: "mcp.tracker.example.com", port: 443, private: true }] },
]);
test("once 8 tokens are ticked, every unticked box is off with At most 8 tokens per entry; unticking one turns them back on", async () => {
  const nine = Array.from({ length: 9 }, (_, i) => "sentry-" + i);
  const meta = [{ name: "grafana", provider: "grafana", label: "Grafana" }].concat(nine.map((name) => ({ name, provider: "sentry", label: "Sentry" })));
  const tokens = ["grafana"].concat(nine);
  const t = await openEdit({ stEntries: meta, docs: { "infra-prod": doc({ tokens, library: [{ kind: "mcp", name: "sentry", tokens: nine.slice(0, 7) }] }) }, profiles: [row({ tokens })] });
  assert.ok(ticksOf(entOf(t, "sentry")).every((x) => !x.disabled), "seven ticked: every box can change");
  setTick(entOf(t, "sentry"), "sentry-7", true);
  let ts = ticksOf(entOf(t, "sentry"));
  assert.deepStrictEqual(ts.map((x) => x.disabled), nine.map((n) => n === "sentry-8"), "eight ticked: the ninth is off");
  assert.strictEqual(ts[8].el.getAttribute("title"), "At most 8 tokens per entry", "the reason shows as the last tick's does: the title");
  assert.strictEqual(t.run("LIB_TOKEN_CAP_REASON"), "At most 8 tokens per entry");
  // A press on the off box is put back: it stays unticked and the choice keeps its eight.
  ts[8].el.checked = true;
  ts[8].el.onchange();
  assert.strictEqual(ticksOf(entOf(t, "sentry"))[8].on, false);
  setTick(entOf(t, "sentry"), "sentry-0", false);
  assert.ok(ticksOf(entOf(t, "sentry")).every((x) => !x.disabled), "seven again: every box can change");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "sentry", tokens: nine.slice(1, 8) }]);
});

const tickerOver = (saved) => bearerOver([{ kind: "mcp", name: "tracker" }].map((p) => (saved ? Object.assign(p, { tokens: saved }) : p)), { stEntries: KB_TOKENS });

test("a bearer entry's default token shows ticked, and its last tick is disabled with Turn the entry off to stop using it", async () => {
  const t = await openEdit(tickerOver());
  const e = entOf(t, "tracker");
  assert.deepStrictEqual(tickRows(e), [["tracker", true], ["tracker-b", false]], "the sends-to-host candidates, in meta order; the entry's own token is ticked");
  assert.deepStrictEqual(ticksOf(e).map((x) => x.disabled), [true, false]);
  assert.strictEqual(ticksOf(e)[0].el.getAttribute("title"), "Turn the entry off to stop using it");
  assert.strictEqual(t.run("LIB_LAST_TOKEN_REASON"), "Turn the entry off to stop using it");
  assert.deepStrictEqual(texts(e, "lib-need"), [], "the default is a choice already: no problem line");
  // A click on the disabled last tick is put back: nothing changes, nothing is saved.
  const before = t.run("pfvEditDirty(pfvState.edits.library)");
  const last = ticksOf(e)[0].el;
  last.checked = false;
  last.onchange();
  assert.strictEqual(ticksOf(entOf(t, "tracker"))[0].on, true);
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), before);
  // Ticking the other keeps the default ticked (what showed is what is saved); now either may go, but never the last.
  setTick(entOf(t, "tracker"), "tracker-b", true);
  assert.deepStrictEqual(tickRows(entOf(t, "tracker")), [["tracker", true], ["tracker-b", true]]);
  assert.deepStrictEqual(ticksOf(entOf(t, "tracker")).map((x) => x.disabled), [false, false]);
  setTick(entOf(t, "tracker"), "tracker", false);
  assert.deepStrictEqual(tickRows(entOf(t, "tracker")), [["tracker", false], ["tracker-b", true]]);
  assert.deepStrictEqual(ticksOf(entOf(t, "tracker")).map((x) => x.disabled), [false, true], "the one left is the last");
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library.filter((p) => p.name === "tracker"), [{ kind: "mcp", name: "tracker", tokens: ["tracker-b"] }]);
});

test("a bearer entry never saves an empty choice: a saved single token is the last tick too", async () => {
  const t = await openEdit(tickerOver(["tracker-b"]));
  assert.deepStrictEqual(tickRows(entOf(t, "tracker")), [["tracker", false], ["tracker-b", true]]);
  assert.deepStrictEqual(ticksOf(entOf(t, "tracker")).map((x) => x.disabled), [false, true]);
  assert.deepStrictEqual(texts(entOf(t, "tracker"), "lib-need"), []);
});

test("a bearer entry with one candidate and no choice draws no ticks", async () => {
  const t = await openEdit(bearerOver([{ kind: "mcp", name: "tracker" }]));
  assert.strictEqual(ticksOf(entOf(t, "tracker")).length, 0);
});

test("a bearer token that no longer sends to the host is listed ticked with its line; a private-only token is no candidate", async () => {
  const t = await openEdit(tickerOver(["tracker-8443", "tracker-b"]));
  const e = entOf(t, "tracker");
  assert.deepStrictEqual(tickRows(e), [["tracker", false], ["tracker-b", true], ["tracker-8443", true]]);
  assert.deepStrictEqual(texts(e, "lib-need"), ["tracker-8443: no longer in this project"]);
  assert.deepStrictEqual(ticksOf(e).map((x) => x.prod), [false, false, false], "a private-only token (even a PROD one) is not a candidate, so it is not drawn");
});

test("a remote entry's tick then untick leaves no choice saved: the draft equals the stored project and Save stays off", async () => {
  const t = await openEdit(tickerOver());
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), false);
  setTick(entOf(t, "tracker"), "tracker-b", true);
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), true);
  setTick(entOf(t, "tracker"), "tracker-b", false);
  assert.deepStrictEqual(tickRows(entOf(t, "tracker")), [["tracker", true], ["tracker-b", false]]);
  assert.strictEqual("tokens" in t.run("pfvState.edits.library.values.picks.find((p) => p.name === 'tracker')"), false, "no tokens key, so the grant stays the default one");
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), false, "nothing differs from the saved project");
});

test("a remote entry with tokens saved before keeps [default] when edited back to it", async () => {
  const t = await openEdit(tickerOver(["tracker", "tracker-b"]));
  setTick(entOf(t, "tracker"), "tracker-b", false);
  assert.deepStrictEqual(t.run("pfvState.edits.library.values.picks.find((p) => p.name === 'tracker').tokens"), ["tracker"], "their explicit choice");
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), true);
});

// --- program folders (slice 3a) -----------------------------------------------------------------------

const folder = (name, p, programs) => ({ name, kind: "folder", origin: "added", source: { type: "folder" }, path: p, programs, version: {}, scripts: 0, extra: [], on_in: [] });
const LONG = "/home/user/work/platform/release-engineering/tools/bin";
const FOLDERS = [folder("ops-scripts", "/home/user/ops/bin", 8), folder("release-tools", LONG, 2), folder("old-wrappers", "/home/user/scripts/wrappers", -1)];
const PLUGIN = { name: "deploy-tools", kind: "plugin", origin: "added", source: { type: "git" }, plugin: {}, version: {}, scripts: 0, extra: [], on_in: [] };
const fpick = (name) => ({ kind: "folder", name });
const FOLDER_PICKS = [fpick("old-wrappers"), fpick("ops-scripts"), { kind: "mcp", name: "grafana" }];
const withFolders = (over) => Object.assign({ libEntries: ENTRIES.concat(PLUGIN, FOLDERS), docs: { "infra-prod": doc({ library: FOLDER_PICKS.map((p) => Object.assign({}, p)) }) }, profiles: [row({ library: FOLDER_PICKS })] }, over);
const needs = (t, name) => texts(entOf(t, name), "lib-need");
const foot = (t) => texts(block(t, "library"), "pfv-fnote");
const settle = async () => { for (let i = 0; i < 5; i++) await tick(); };

test("folders: the read view's Program folders row is last, with its count", async () => {
  const t = await show(withFolders());
  await settle();
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "grafana", []], ["Program folders", "old-wrappers, ops-scripts", ["1 needs attention"]]]);
});

test("folders: the editor's last group is Program folders, a tick each with its path in mono, and a gone one ticked says so", async () => {
  const t = await openEdit(withFolders());
  await settle();
  assert.deepStrictEqual(texts(block(t, "library"), "lib-grp"), ["MCP servers", "Skills", "Plugins", "Program folders"]);
  const names = ["ops-scripts", "release-tools", "old-wrappers"];
  assert.deepStrictEqual(names.map((n) => tickOf(entOf(t, n)).checked), [true, false, true]);
  assert.deepStrictEqual(names.map((n) => texts(entOf(t, n), "pfv-check-d")), [["/home/user/ops/bin"], [LONG], ["/home/user/scripts/wrappers"]]);
  assert.strictEqual(byCls(entOf(t, "release-tools"), "pfv-mono").length, 1);
  assert.deepStrictEqual(names.map((n) => needs(t, n)), [[], [], ["The folder is not on this machine."]]);
  assert.strictEqual(byCls(entOf(t, "ops-scripts"), "chip").length, 0);
  toggle(entOf(t, "old-wrappers"), false);
  assert.deepStrictEqual(needs(t, "old-wrappers"), []);
});

test("folders: a changed folder pick says the next session gets a new box; another change keeps the library's own line", async () => {
  const NEW_BOX = "Saving gives the next session a new box. Running sessions keep theirs.";
  const OWN = "A library change reaches new sessions only.";
  const t = await openEdit(withFolders());
  await settle();
  toggle(entOf(t, "sentry"), true);
  assert.deepStrictEqual(foot(t), [OWN]);
  toggle(entOf(t, "release-tools"), true);
  assert.deepStrictEqual(foot(t), [NEW_BOX]);
  toggle(entOf(t, "release-tools"), false);
  assert.deepStrictEqual(foot(t), [OWN]);
  toggle(entOf(t, "ops-scripts"), false);
  assert.deepStrictEqual(foot(t), [NEW_BOX]);
});

test("folders: the save's refusals (an overlap, too many) are shown in the Library block in the server's words", async () => {
  for (const [field, words] of [
    ["library[0]", "The program folder ops-scripts overlaps /home/user/ops, which this project can read. Remove one of them."],
    ["library", "A project can turn on at most 8 program folders."],
  ]) {
    const t = await openEdit(withFolders());
    await settle();
    const before = t.box.api;
    t.box.api = async (p, o) => {
      if (o && o.method === "PUT") throw Object.assign(new Error(words), { status: 400, body: { error: words, field } });
      return before(p, o);
    };
    toggle(entOf(t, "release-tools"), true);
    assert.strictEqual(await t.box.pfvSaveBlock("library"), false);
    assert.ok(block(t, "library").textContent.includes(words), block(t, "library").textContent);
  }
});

test("folders on a Mac: a ticked folder says it is not shared, or waits for Apply, each with its own link; off a Mac nothing is asked", async () => {
  // The words are typed here (W20, W20p). The tick above holds the name, so neither line repeats it.
  for (const [state, words, link] of [
    ["not_shared", "Not shared with the box VM, so a box can't read it.", "Share this folder…"],
    ["pending", "Added to the box VM folders but not applied yet, so a box can't read it.", "Open VM folders"],
  ]) {
    const asked = [];
    const t = await show(withFolders({ vmFoldersOn: true }));
    // A stand-in for vmfolders.js' own check (the page loads that file over anything set before it).
    t.box.vmrpCheck = (path) => { asked.push(path); return Promise.resolve({ state, folder: path }); };
    assert.strictEqual(t.box.pfvOpenBlock("library"), true);
    await settle();
    const e = entOf(t, "ops-scripts");
    const line = byCls(e, "lib-need");
    assert.strictEqual(line.length, 1, state);
    assert.strictEqual(line[0].textContent, words + " " + link);
    assert.deepStrictEqual(e.all((n) => n.tag === "button").map((b) => b.textContent), [link], state);
    assert.deepStrictEqual(needs(t, "release-tools"), [], "an unticked folder says nothing");
    assert.ok(!asked.includes("/home/user/scripts/wrappers"), "a folder that is gone is not asked about");
  }
  const asked = [];
  const off = await show(withFolders());
  off.box.api = ((before) => async (p, o) => { asked.push(p); return before(p, o); })(off.box.api);
  assert.strictEqual(off.box.pfvOpenBlock("library"), true);
  await settle();
  assert.deepStrictEqual(needs(off, "ops-scripts"), []);
  assert.deepStrictEqual(asked.filter((p) => p.startsWith("/api/vm-folders/")), []);
});

test("folders: a character that turns text in a path is drawn as a visible marker", async () => {
  const turned = folder("ops-scripts", "/home/user/ops/\u202Enib", 8);
  const t = await openEdit(withFolders({ libEntries: ENTRIES.concat(turned) }));
  await settle();
  assert.deepStrictEqual(texts(entOf(t, "ops-scripts"), "pfv-mono"), ["/home/user/ops/\u27E6U+202E\u27E7nib"]);
  assert.ok(!block(t, "library").textContent.includes("\u202E"), "the character itself is nowhere in the block");
});

test("folders: desktop.css lets a long path wrap under its tick", () => {
  const css = read("desktop.css");
  assert.match(css, /#pfv \.lib-ent \.pfv-check-t \{[^}]*min-width: 0/);
  assert.match(css, /#pfv \.lib-ent \.pfv-mono \{[^}]*overflow-wrap: anywhere/);
});

// --- tools ------------------------------------------------------------------------------------------

// A tool as GET /api/library answers it (internal/web/library_api.go).
const tool = (name, state, over, entry) => Object.assign({
  name, kind: "tool", origin: "shipped", description: "Does " + name + " things", source: { type: "release" }, version: {}, scripts: 0, extra: [], on_in: [],
  tool: Object.assign({ version: "1.0.0", installer: "release", host: "github.com", programs: [name], hosts: [], recent: false, state }, over),
}, entry);
const TOOLS = [
  tool("kubectl", "ready"),
  tool("terragrunt", "not_installed"),
  tool("gitleaks", "failed", { failed_code: "download", failed_text: "The download failed." }),
  tool("eksctl", "installing"),
  tool("gcloud", "no_arch"),
  tool("sops", "failed", { failed_code: "cancelled" }),
  tool("ops-cli", "not_installed", {}, { origin: "added", description: "" }),
];
const tpick = (name) => ({ kind: "tool", name });
const TOOL_PICKS = ["kubectl", "terragrunt", "gitleaks", "eksctl", "gcloud", "sops"].map(tpick).concat({ kind: "mcp", name: "grafana" });
const toolsIn = (states) => ENTRIES.concat(PLUGIN, FOLDERS, TOOLS.map((e) => (states && states[e.name] ? tool(e.name, states[e.name]) : e)));

// The page's own timers, held so a test runs them itself.
function fakeTimers() {
  const timers = [];
  let id = 0;
  return {
    timers,
    setTimeout: (fn, ms) => { timers.push({ id: ++id, fn, ms }); return id; },
    clearTimeout: (i) => { const at = timers.findIndex((x) => x.id === i); if (at >= 0) timers.splice(at, 1); },
  };
}
const fire = async (clock) => { for (const x of clock.timers.splice(0)) x.fn(); await settle(); };

// o.picks: what the project turns on; o.over: what else page() takes; o.api(method, path): an answer of its own, undefined for the harness'.
async function toolsPage(o) {
  const opts = o || {};
  const picks = opts.picks || TOOL_PICKS;
  const clock = fakeTimers();
  const t = page(Object.assign({
    libEntries: toolsIn(), docs: { "infra-prod": doc({ library: picks.map((p) => Object.assign({}, p)) }) }, profiles: [row({ library: picks })],
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout,
  }, opts.over));
  t.clock = clock;
  const before = t.box.api;
  t.box.api = async (p, op) => {
    const own = opts.api && opts.api((op && op.method) || "GET", p);
    if (own === undefined) return before(p, op);
    t.calls.push(((op && op.method) || "GET") + " " + p);
    if (own instanceof Error) throw own;
    return own;
  };
  if (opts.before) opts.before(t); // what the page holds before the project is first shown
  await t.box.pfvShow("infra-prod");
  await settle();
  if (opts.edit !== false) {
    assert.strictEqual(t.box.pfvOpenBlock("library"), true);
    await settle();
  }
  return t;
}
const actsOf = (e) => e.all((n) => n.tag === "button").map((n) => n.textContent);
const linkOf = (e, word) => e.all((n) => n.tag === "button" && n.textContent === word)[0];
const click = async (b) => { await b.onclick(); await settle(); };
const toolNames = (t) => {
  const sec = block(t, "library");
  const lists = byCls(sec, "lib-list");
  return byCls(lists[lists.length - 1], "lib-ent").map((e) => texts(e, "pfv-nm")[0]);
};

test("tools: the editor's last group is Tools, a tick each with its words", async () => {
  const t = await toolsPage();
  assert.deepStrictEqual(texts(block(t, "library"), "lib-grp"), ["MCP servers", "Skills", "Plugins", "Program folders", "Tools"]);
  assert.deepStrictEqual(toolNames(t), TOOLS.map((e) => e.name));
  assert.deepStrictEqual(texts(entOf(t, "kubectl"), "pfv-check-d"), ["Does kubectl things"]);
  assert.deepStrictEqual(texts(entOf(t, "ops-cli"), "pfv-check-d"), ["Download from github.com"]);
  assert.strictEqual(byCls(entOf(t, "kubectl"), "chip").length, 0);
  assert.ok(!block(t, "library").textContent.includes("[object"));
});

test("tools: the line under a ticked tool says what is wrong, with the one action that fixes it", async () => {
  const t = await toolsPage();
  const rows = TOOLS.map((e) => [e.name, needs(t, e.name), actsOf(entOf(t, e.name))]);
  assert.deepStrictEqual(rows, [
    ["kubectl", [], []],
    ["terragrunt", ["Not installed yet. Install"], ["Install"]],
    ["gitleaks", ["Its install failed. Show what happened"], ["Show what happened"]],
    ["eksctl", ["Installing…"], []],
    ["gcloud", ["Not available for this computer's processor."], []],
    ["sops", ["Not installed yet. Install"], ["Install"]],
    ["ops-cli", [], []],
  ]);
  assert.ok(hasCls("lib-busy")(byCls(entOf(t, "eksctl"), "lib-need")[0]), "installing is muted, not amber");
  assert.ok(!hasCls("lib-busy")(byCls(entOf(t, "terragrunt"), "lib-need")[0]));
  assert.strictEqual(linkOf(entOf(t, "terragrunt"), "Install").getAttribute("aria-label"), "Install terragrunt");
  assert.strictEqual(linkOf(entOf(t, "gitleaks"), "Show what happened").getAttribute("aria-label"), "Show what happened to gitleaks");
});

test("tools: shipped tools that are not installed and not turned on draw no line, no action and no count", async () => {
  const shipped = ["a-tool", "b-tool", "c-tool", "d-tool", "e-tool", "f-tool"].map((n) => tool(n, "not_installed"));
  const t = await toolsPage({ picks: [{ kind: "mcp", name: "playwright" }], edit: false, over: { libEntries: ENTRIES.concat(shipped) } });
  assert.deepStrictEqual(arows(block(t, "library")).map((r) => [r[0], r[2]]), [["MCP", []]], "no Tools row");
  t.box.pfvOpenBlock("library");
  await settle();
  const ents6 = shipped.map((e) => entOf(t, e.name));
  assert.deepStrictEqual(ents6.map((e) => [byCls(e, "lib-need").length, actsOf(e).length]), shipped.map(() => [0, 0]));
  assert.strictEqual(t.clock.timers.filter((x) => x.ms === 2000).length, 0, "nothing is asked again");
});

test("tools: Install works with unsaved ticks, the just-ticked tool included, and keeps them; the line goes when it is ready", async () => {
  const states = {};
  const t = await toolsPage({ picks: [{ kind: "mcp", name: "grafana" }] });
  toggle(entOf(t, "terragrunt"), true);
  toggle(entOf(t, "sentry"), true);
  const install = linkOf(entOf(t, "terragrunt"), "Install");
  assert.strictEqual(install.getAttribute("aria-disabled"), null, "it does not wait for Save");
  assert.strictEqual(linkOf(entOf(t, "sentry"), "Add access").getAttribute("aria-disabled"), "true", "the block's other links still wait");
  const picks = () => t.run("JSON.stringify(pfvState.edits.library.values.picks.map((p) => p.name).sort())");
  const wanted = picks();
  states.terragrunt = "installing";
  t.box.libEntries = toolsIn(states);
  t.calls.length = 0;
  install.focus();
  await click(install);
  assert.strictEqual(t.box.document.activeElement, tickOf(entOf(t, "terragrunt")), "the link is gone: focus stays by the tool");
  assert.deepStrictEqual(t.calls, ["POST /api/library/entries/tool/terragrunt/install"], "one step, where the user is");
  assert.deepStrictEqual(needs(t, "terragrunt"), ["Installing…"]);
  assert.strictEqual(picks(), wanted);
  assert.strictEqual(tickOf(entOf(t, "terragrunt")).checked, true);
  // eksctl installs already, so the list is asked for again until nothing does.
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [2000]);
  states.terragrunt = "ready";
  states.eksctl = "ready";
  t.box.libEntries = toolsIn(states);
  await fire(t.clock);
  assert.deepStrictEqual(needs(t, "terragrunt"), []);
  assert.strictEqual(picks(), wanted);
  assert.deepStrictEqual(t.clock.timers, [], "and no more");
  assert.deepStrictEqual(t.box.puts, [], "nothing was saved");
});

test("tools: an install the server refuses says why under the tool and keeps the ticks; the next try clears it", async () => {
  let refuse = true;
  const t = await toolsPage({ api: (m) => (m === "POST" ? (refuse ? new Error("The tool store cannot be written.") : null) : undefined) });
  await click(linkOf(entOf(t, "terragrunt"), "Install"));
  assert.deepStrictEqual(needs(t, "terragrunt"), ["Not installed yet. Install", "The tool store cannot be written."]);
  assert.strictEqual(tickOf(entOf(t, "terragrunt")).checked, true);
  refuse = false;
  await click(linkOf(entOf(t, "terragrunt"), "Install"));
  assert.deepStrictEqual(needs(t, "terragrunt"), ["Not installed yet. Install"]);
});

test("tools: a list read that was already on its way when Install was pressed does not stand as the answer", async () => {
  const t = await toolsPage();
  let release;
  const before = t.box.api;
  t.box.api = (p, o) => {
    if (p === "/api/library" && !release) return new Promise((r) => { release = () => r({ entries: toolsIn() }); });
    return before(p, o);
  };
  t.run("pflLoad(true)");
  t.box.libEntries = toolsIn({ terragrunt: "installing" });
  const done = linkOf(entOf(t, "terragrunt"), "Install").onclick();
  await settle();
  release();
  await done;
  await settle();
  assert.deepStrictEqual(needs(t, "terragrunt"), ["Installing…"]);
});

test("tools: Show what happened opens the log with unsaved ticks, and keeps them", async () => {
  const dialogs = [];
  const fetched = [];
  const over = {
    askDialog: async (o) => { dialogs.push(o); return null; },
    fetch: async (url) => { fetched.push(url); return { ok: true, status: 200, text: async () => "line one\n" }; },
  };
  const t = await toolsPage({ over });
  toggle(entOf(t, "sentry"), true);
  const log = linkOf(entOf(t, "gitleaks"), "Show what happened");
  assert.strictEqual(log.getAttribute("aria-disabled"), null);
  await click(log);
  assert.deepStrictEqual(fetched, ["/api/library/entries/tool/gitleaks/log"]);
  assert.strictEqual(dialogs.length, 1);
  assert.strictEqual(dialogs[0].title, "gitleaks");
  assert.strictEqual(tickOf(entOf(t, "sentry")).checked, true);
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.library)"), true);
});

test("tools: closing the log gives the focus back to the link, or to what a redraw put in its place", async () => {
  let during = async () => {};
  const over = {
    askDialog: async () => { Node.focused = null; await during(); return { outcome: "cancel" }; },
    fetch: async () => ({ ok: true, status: 200, text: async () => "line one\n" }),
  };
  const t = await toolsPage({ over });
  const link = () => linkOf(entOf(t, "gitleaks"), "Show what happened");
  const first = link();
  await click(first);
  assert.strictEqual(t.box.document.activeElement, first);

  during = async () => {
    first.isConnected = false;
    t.box.libEntries = toolsIn({ eksctl: "ready" });
    await t.box.pflReask();
    await settle();
  };
  await click(first);
  assert.notStrictEqual(link(), first, "drawn again");
  assert.strictEqual(t.box.document.activeElement, link());

  const second = link();
  during = async () => {
    second.isConnected = false;
    t.box.libEntries = toolsIn({ eksctl: "ready", gitleaks: "ready" });
    await t.box.pflReask();
    await settle();
  };
  await click(second);
  assert.strictEqual(t.box.document.activeElement, tickOf(entOf(t, "gitleaks")), "no link left: the tool's tick");
});

test("tools: while the Library tab asks during an install, the project page does not ask as well", async () => {
  const t = await toolsPage({ picks: [tpick("eksctl")], edit: false });
  const asked = t.box.libGets.length;
  t.run("libtTimer = 1"); // the tab's own poll is waiting
  await fire(t.clock);
  assert.strictEqual(t.box.libGets.length, asked);
  t.run("pflAdopt(pflEntries())"); // what the tab read is handed over
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [2000]);
  t.run("libtTimer = null"); // the tab stopped asking: the page goes on
  await fire(t.clock);
  assert.strictEqual(t.box.libGets.length, asked + 1);
});

test("tools: a read view that never asked for the list itself still sees an install end while the Library tab's poll waits", async () => {
  // The Library tab read the list, with eksctl installing, before the project page was first shown.
  const tab = (t) => { t.box.fresh = toolsIn(); t.run("libState.entries = fresh; libtTimer = 1"); };
  const t = await toolsPage({ picks: [tpick("eksctl")], edit: false, before: tab });
  assert.deepStrictEqual(arows(block(t, "library")), [["Tools", "eksctl", []]]);
  assert.strictEqual(t.box.libGets.length, 0, "the list at hand is enough to draw it");
  t.box.libEntries = toolsIn({ eksctl: "failed" });
  await fire(t.clock);
  assert.deepStrictEqual(arows(block(t, "library")), [["Tools", "eksctl", ["1 needs attention"]]]);
});

test("desktop.css keeps the group gap under a refusal, and app.css keeps a tool line's Open VM folders inline", () => {
  assert.match(read("desktop.css"), /#pfv \.pfv-form > \.lib-list \+ \.lib-grp, #page-host > #settings-modal\.as-page #pfv \.pfv-form > \.pfv-ferr \+ \.lib-grp \{ margin-top: 18px; \}/);
  assert.match(read("app.css"), /^ {4}\.lib-need \.btn\.vm-share-link\.vm-inline \{ display: inline; height: auto; min-height: 0; margin: 0; vertical-align: baseline; \}$/m);
});

test("tools: a refused Install leaves the focus on the link, so it can be tried again", async () => {
  const t = await toolsPage({ picks: [tpick("terragrunt")] });
  const api = t.box.api;
  t.box.api = async (url, o) => { if (/\/install$/.test(url)) throw new Error("no room"); return api(url, o); };
  const install = linkOf(entOf(t, "terragrunt"), "Install");
  install.focus();
  // A browser takes the focus from a button that is switched off while its request runs.
  let off = false;
  Object.defineProperty(install, "disabled", { get: () => off, set: (v) => { off = v; if (v && Node.focused === install) Node.focused = null; } });
  await click(install);
  const again = linkOf(entOf(t, "terragrunt"), "Install");
  assert.ok(needs(t, "terragrunt").some((n) => n.includes("no room")), "the reason is under the tool");
  assert.strictEqual(t.box.document.activeElement, again);
});

test("tools: a redraw the list's poll brings keeps the focus without moving the page", async () => {
  const t = await toolsPage({ picks: [tpick("eksctl")] });
  const before = tickOf(entOf(t, "kubectl"));
  before.focus();
  t.box.libEntries = toolsIn({ eksctl: "ready" });
  await fire(t.clock);
  const after = tickOf(entOf(t, "kubectl"));
  assert.notStrictEqual(after, before, "drawn again");
  assert.strictEqual(t.box.document.activeElement, after);
  assert.strictEqual(after.focusOpts && after.focusOpts.preventScroll, true);
  toggle(entOf(t, "kubectl"), true); // the user's own click draws it again too, and may scroll
  assert.strictEqual(tickOf(entOf(t, "kubectl")).focusOpts, undefined);
});

test("tools: while the list cannot be read the block asks further apart, and a redraw waits for a change", async () => {
  const t = await toolsPage();
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [2000]);
  const tickEl = tickOf(entOf(t, "kubectl"));
  await fire(t.clock);
  assert.strictEqual(tickOf(entOf(t, "kubectl")), tickEl, "the same list: the form is not drawn again, so a click on it is not lost");
  t.box.libFail = new Error("fetch failed");
  await fire(t.clock);
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [4000]);
  await fire(t.clock);
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [8000]);
  t.box.libFail = null;
  await fire(t.clock);
  assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [2000]);
});

test("tools: the read view asks while a tool installs, and its count follows", async () => {
  const t = await toolsPage({ picks: [tpick("eksctl")], edit: false });
  assert.deepStrictEqual(arows(block(t, "library")), [["Tools", "eksctl", []]]);
  t.box.libEntries = toolsIn({ eksctl: "failed" });
  await fire(t.clock);
  assert.deepStrictEqual(arows(block(t, "library")), [["Tools", "eksctl", ["1 needs attention"]]]);
  assert.deepStrictEqual(t.clock.timers, []);
});

test("tools: a changed tool pick says the next session gets a new box", async () => {
  const t = await toolsPage({ picks: [{ kind: "mcp", name: "grafana" }] });
  toggle(entOf(t, "kubectl"), true);
  assert.deepStrictEqual(foot(t), ["Saving gives the next session a new box. Running sessions keep theirs."]);
  toggle(entOf(t, "kubectl"), false);
  assert.deepStrictEqual(foot(t), ["A library change reaches new sessions only."]);
});

test("tools: a Save sends the tool picks", async () => {
  const t = await toolsPage({ picks: [{ kind: "mcp", name: "grafana" }] });
  toggle(entOf(t, "terragrunt"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library.filter((p) => p.kind === "tool"), [tpick("terragrunt")]);
});

const MAC_LINE = (name) => name + " \u2014 needs a box VM restart first: press Apply in Settings \u203a VM folders";
const notShared = (on) => toolsIn().map((e) => (e.name === "kubectl" ? tool("kubectl", "ready", on ? { not_shared: true } : {}) : e));

test("tools on a Mac: a tool that the list says the box VM lacks says so, with the way to Apply, and counts", async () => {
  const over = { vmFoldersOn: true, libEntries: notShared(true) };
  const t = await toolsPage({ picks: [tpick("kubectl"), tpick("opentofu")], over: Object.assign({}, over, { libEntries: notShared(true).concat(tool("opentofu", "ready")) }) });
  assert.deepStrictEqual(needs(t, "kubectl"), [MAC_LINE("kubectl") + " Open VM folders"]);
  assert.deepStrictEqual(actsOf(entOf(t, "kubectl")), ["Open VM folders"]);
  assert.match(linkOf(entOf(t, "kubectl"), "Open VM folders").className, /\bvm-inline\b/, "a tool line's link follows its sentence");
  assert.deepStrictEqual(needs(t, "opentofu"), [], "the field is each tool's own");
  assert.strictEqual(t.calls.filter((c) => c.includes("/api/vm-folders")).length, 0, "the list says it: nothing else is asked");
  const read = await toolsPage({ picks: [tpick("kubectl")], over, edit: false });
  assert.deepStrictEqual(arows(block(read, "library")), [["Tools", "kubectl", ["1 needs attention"]]]);
});

test("tools on a Mac: the page shown again asks for the list, so a VM restart that was applied ends the line", async () => {
  const t = await toolsPage({ picks: [tpick("kubectl")], over: { vmFoldersOn: true, libEntries: notShared(true) }, edit: false });
  const asked = t.box.libGets.length;
  t.box.libEntries = notShared(false);
  await t.box.pfvShow("infra-prod");
  await settle();
  assert.strictEqual(t.box.libGets.length, asked + 1);
  assert.deepStrictEqual(arows(block(t, "library")), [["Tools", "kubectl", []]]);
  await t.box.pfvShow("infra-prod");
  await settle();
  assert.strictEqual(t.box.libGets.length, asked + 1, "nothing waits for a restart: the list at hand is enough");
});

// --- an MCP server that runs a program from a tool ---------------------------------------------------------------------

const server = (name, from) => ({ name, kind: "mcp", origin: "added", source: { type: "tool", tool: from, command: from }, version: {}, scripts: 0, extra: [], on_in: [] });
const SERVERS = [server("kube-mcp", "kubectl"), server("tg-mcp", "terragrunt"), server("leaks-mcp", "gitleaks"), server("eks-mcp", "eksctl"), server("gc-mcp", "gcloud"), server("lost-mcp", "gone-tool")];
const serverPage = (o) => toolsPage(Object.assign({ picks: SERVERS.map((s) => ({ kind: "mcp", name: s.name })) }, o, { over: Object.assign({ libEntries: toolsIn().concat(SERVERS) }, o && o.over) }));

test("a server from a tool says under its tick why that tool would keep it out, with no action of the tool's", async () => {
  const t = await serverPage();
  assert.deepStrictEqual(SERVERS.map((s) => [s.name, needs(t, s.name), actsOf(entOf(t, s.name))]), [
    ["kube-mcp", [], []],
    ["tg-mcp", ["Its tool terragrunt is not installed."], []],
    ["leaks-mcp", ["The install of its tool gitleaks failed."], []],
    ["eks-mcp", ["Its tool eksctl is installing."], []],
    ["gc-mcp", ["Its tool gcloud is not available for this computer's processor."], []],
    ["lost-mcp", ["Its tool gone-tool is no longer in your Library."], []],
  ]);
  assert.ok(hasCls("lib-busy")(byCls(entOf(t, "eks-mcp"), "lib-need")[0]), "installing is muted");
  assert.ok(!hasCls("lib-busy")(byCls(entOf(t, "tg-mcp"), "lib-need")[0]));
  assert.deepStrictEqual(texts(entOf(t, "tg-mcp"), "pfv-check-d"), ["terragrunt"], "where it comes from");
});

test("a server whose tool keeps it out counts on the read view; one whose tool installs does not", async () => {
  const t = await serverPage({ edit: false });
  assert.deepStrictEqual(arows(block(t, "library"))[0][2], ["4 need attention"]);
});

test("a server whose ready tool has no program of its command says so, and counts", async () => {
  const other = Object.assign(server("ctx-mcp", "kubectl"), { source: { type: "tool", tool: "kubectl", command: "kubectx" } });
  const early = Object.assign(server("tg-mcp", "terragrunt"), { source: { type: "tool", tool: "terragrunt", command: "tg-server" } });
  const o = { picks: [{ kind: "mcp", name: "ctx-mcp" }, { kind: "mcp", name: "tg-mcp" }], over: { libEntries: toolsIn().concat(other, early) } };
  const t = await serverPage(o);
  assert.deepStrictEqual(needs(t, "ctx-mcp"), ["Its tool kubectl has no program kubectx."]);
  assert.deepStrictEqual(needs(t, "tg-mcp"), ["Its tool terragrunt is not installed."], "what stops the tool comes first");
  const read = await serverPage(Object.assign({ edit: false }, o));
  assert.deepStrictEqual(arows(block(read, "library"))[0][2], ["2 need attention"]);
});

test("a ticked or unticked server that runs from a tool says the next session gets a new box, as the tool's own tick does", async () => {
  const NEW_BOX = "Saving gives the next session a new box. Running sessions keep theirs.";
  const OWN = "A library change reaches new sessions only.";
  const t = await serverPage({ picks: [{ kind: "mcp", name: "kube-mcp" }] });
  toggle(entOf(t, "tg-mcp"), true);
  assert.deepStrictEqual(foot(t), [NEW_BOX]);
  toggle(entOf(t, "tg-mcp"), false);
  assert.deepStrictEqual(foot(t), [OWN]);
  toggle(entOf(t, "kube-mcp"), false);
  assert.deepStrictEqual(foot(t), [NEW_BOX], "unticking a stored one");
  toggle(entOf(t, "kube-mcp"), true);
  toggle(entOf(t, "grafana"), true);
  assert.deepStrictEqual(foot(t), [OWN], "a server with an address mounts nothing");
});

test("a server from a tool the box VM lacks says so under the server's name, with the way to Apply", async () => {
  const t = await serverPage({ over: { vmFoldersOn: true, libEntries: notShared(true).concat(SERVERS) } });
  assert.deepStrictEqual(needs(t, "kube-mcp"), [MAC_LINE("kube-mcp") + " Open VM folders"]);
});

test("tools: a list the Library tab reads later reaches the project page, so a tool installed there is not still missing here", async () => {
  for (const edit of [false, true]) {
    const t = await toolsPage({ picks: [tpick("terragrunt")], edit });
    const shown = () => (edit ? needs(t, "terragrunt") : arows(block(t, "library"))[0][2]);
    assert.strictEqual(shown().length, 1);
    t.box.fresh = toolsIn({ terragrunt: "ready" });
    t.run("libState.entries = fresh; libtAfterRender({})");
    await settle();
    assert.deepStrictEqual(shown(), [], edit ? "the open form" : "the read view");
  }
});

test("tools: after a sign-out the project page stops asking", async () => {
  const t = await toolsPage();
  t.box.libFail = Object.assign(new Error("unauthorized"), { status: 401 });
  const asked = t.box.libGets.length;
  await fire(t.clock);
  assert.strictEqual(t.box.libGets.length, asked + 1);
  assert.deepStrictEqual(t.clock.timers, []);
});

test("tools: an answer ends a long wait that was set while the list could not be read", async () => {
  for (const [name, answer] of [
    ["an ask of the page's own", "pflLoad(true)"],
    ["the Library tab's list, unchanged", "pflAdopt(pflEntries().slice())"],
  ]) {
    const t = await toolsPage();
    t.box.libFail = new Error("fetch failed");
    await fire(t.clock);
    await fire(t.clock);
    assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [8000], name);
    t.box.libFail = null;
    t.run(answer);
    await settle();
    assert.deepStrictEqual(t.clock.timers.map((x) => x.ms), [2000], name);
  }
});

test("tools: the Library tab's list starts no ask for a project page that was never opened", async () => {
  const clock = fakeTimers();
  const t = page({ setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout });
  t.box.fresh = toolsIn(); // eksctl installs
  t.run("libState.entries = fresh; libtAfterRender({})");
  await settle();
  assert.strictEqual(clock.timers.length, 1, "the tab's own look at the list, and no second one");
  assert.deepStrictEqual(t.box.libGets, []);
});

test("tools: a long wait set before any answer of the page's own still ends with the tab's list", async () => {
  const clock = fakeTimers();
  const t = page({ setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout, libFail: new Error("fetch failed") });
  t.box.fresh = toolsIn();
  t.run("libState.entries = fresh; pflWatch()");
  await fire(clock);
  assert.deepStrictEqual(clock.timers.map((x) => x.ms), [4000]);
  t.run("pflAdopt(libState.entries)");
  assert.deepStrictEqual(clock.timers.map((x) => x.ms), [2000]);
});

test("folders on a Mac: the line's link looks as in the Library tab: the accent, flush with the words", () => {
  // app.css loads before kit.css: the rule needs more weight than .btn-ghost and .btn-sm, and it must hold outside any media block.
  const css = read("app.css");
  assert.match(css, /^ {4}\.vmrp-lines \.btn\.vm-share-link, \.lib-need \.btn\.vm-share-link \{ color: var\(--accent\); padding: 0; margin-bottom: 8px; \}$/m);
  assert.match(css, /^ {4}\.vmrp-lines \.btn\.vm-share-link:hover, \.lib-need \.btn\.vm-share-link:hover \{ color: var\(--fg\); \}$/m);
});

// --- more folders than a project may turn on -------------------------------------------------------------------------------

const TOO_MANY = "A project can turn on at most 8 program folders.";
const MANY = Array.from({ length: 9 }, (_, i) => folder("more" + (i + 1), "/home/user/more" + (i + 1), 1));
const refused = async (picks, field, words) => {
  const library = picks.map((n) => fpick(n));
  const t = await openEdit(withFolders({ libEntries: ENTRIES.concat(MANY), docs: { "infra-prod": doc({ library }) }, profiles: [row({ library })] }));
  await settle();
  const before = t.box.api;
  t.box.api = async (p, o) => {
    if (o && o.method === "PUT") throw Object.assign(new Error(words), { status: 400, body: { error: words, field } });
    return before(p, o);
  };
  toggle(entOf(t, "sentry"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), false);
  return t;
};
const under = (t) => byCls(block(t, "library"), "pfv-ferr");
const above = (t) => texts(block(t, "library"), "pfv-top-err");

test("folders: too many is said under the folder group, not at the top, and the focus goes to the last ticked folder there", async () => {
  const t = await refused(MANY.map((e) => e.name), "library", TOO_MANY);
  assert.deepStrictEqual(under(t).map((n) => n.textContent), [TOO_MANY]);
  assert.deepStrictEqual(above(t), []);
  const kids = under(t)[0].parent.children;
  assert.strictEqual(kids[kids.indexOf(under(t)[0]) - 1].className, "lib-list", "right after the folders' list");
  assert.ok(kids[kids.indexOf(under(t)[0]) - 1].textContent.includes("more9"));
  const last = tickOf(entOf(t, "more9"));
  assert.strictEqual(Node.focused, last, "the focus brings the sentence into view");
  assert.strictEqual(last.getAttribute("aria-describedby"), under(t)[0].id);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  // A folder tick is the fix: the refusal is stale.
  toggle(entOf(t, "more9"), false);
  assert.deepStrictEqual(under(t), []);
  assert.deepStrictEqual(above(t), []);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-st-invalid"), []);
});

test("folders: another refusal of the library keeps the top of the block", async () => {
  const few = await refused(["more1"], "library", "library: at most 64 entries, got 65");
  assert.deepStrictEqual([under(few).length, above(few).length], [0, 1]);
  const writable = await refused(MANY.map((e) => e.name), "library[0]", "A box can change files here: this folder is inside the folder a box works in (/w). Move the programs to a folder no box works in, then add that one.");
  assert.deepStrictEqual([under(writable).length, above(writable).length], [0, 1]);
});

test("folders: the page's limit is the server's", () => {
  const go = fs.readFileSync(path.join(__dirname, "..", "..", "config", "library.go"), "utf8");
  const server = /^const MaxLibraryFolders = (\d+)$/m.exec(go);
  assert.ok(server, "config/library.go names the limit");
  assert.match(read("pfv-library.js"), new RegExp("^const PFL_MAX_FOLDERS = " + server[1] + ";$", "m"));
});

// --- a folder that overlaps one the project can read (W26) ----------------------------------------------------------------

const OVERLAP = "The program folder more2 overlaps /home/user, which this project can read. Remove one of them.";
const described = (t) => ["more1", "more2", "more3"].filter((n) => tickOf(entOf(t, n)).getAttribute("aria-describedby") !== null);

test("folders: an overlap is said under the folder group, and the focus goes to the folder the server names by its index", async () => {
  // The save sends the picks sorted, folders first: index 1 of what was sent is more2, whatever order the project stores.
  const t = await refused(["more3", "more2", "more1"], "library[1]", OVERLAP);
  assert.deepStrictEqual(under(t).map((n) => n.textContent), [OVERLAP]);
  assert.deepStrictEqual(above(t), []);
  const kids = under(t)[0].parent.children;
  assert.strictEqual(kids[kids.indexOf(under(t)[0]) - 1].className, "lib-list", "right after the folders' list");
  assert.strictEqual(Node.focused, tickOf(entOf(t, "more2")));
  assert.deepStrictEqual(described(t), ["more2"]);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  // A tick of something else is no fix: the same folder stays marked.
  toggle(entOf(t, "grafana"), true);
  assert.deepStrictEqual([under(t).length, described(t)], [1, ["more2"]]);
  // A folder tick is: the refusal and its index are stale.
  toggle(entOf(t, "more1"), false);
  assert.deepStrictEqual([under(t).length, above(t).length, described(t)], [0, 0, []]);
  assert.deepStrictEqual(texts(block(t, "library"), "pfv-st-invalid"), []);
});

test("folders: an overlap with no index, or one that names no folder, goes to the last ticked folder", async () => {
  // Sent: more1, more2, then mcp/sentry at index 2.
  for (const field of ["library", "library[2]", "library[99]"]) {
    const t = await refused(["more2", "more1"], field, OVERLAP);
    assert.deepStrictEqual([under(t).length, above(t).length], [1, 0], field);
    assert.strictEqual(Node.focused, tickOf(entOf(t, "more2")), field);
  }
});

test("folders: a block that was not part of the refused save counts the index in the stored order", async () => {
  const library = ["more3", "more1", "more2"].map((n) => fpick(n));
  const t = await show(withFolders({ libEntries: ENTRIES.concat(MANY), docs: { "infra-prod": doc({ library }) }, profiles: [row({ library })] }));
  await settle();
  assert.strictEqual(t.box.pfvOpenBlock("login"), true);
  t.box.pfvShowError(Object.assign(new Error(OVERLAP), { status: 400, body: { error: OVERLAP, field: "library[0]" } }), "login");
  assert.deepStrictEqual(under(t).map((n) => n.textContent), [OVERLAP]);
  assert.strictEqual(Node.focused, tickOf(entOf(t, "more3")));
});

test("folders: the page knows the overlap by the server's own words", () => {
  const go = fs.readFileSync(path.join(__dirname, "..", "profile_folders.go"), "utf8");
  const server = /^const folderReadableText = "The " \+ box\.ToolFolderKind \+ "([^"]+)"$/m.exec(go);
  assert.ok(server, "profile_folders.go names the words");
  const say = (name, dir) => ("The program folder" + server[1]).replace("%s", () => name).replace("%s", () => dir);
  assert.strictEqual(say("more2", "/home/user"), OVERLAP);
  const t = page(withFolders());
  t.box.words = [OVERLAP, say("more2", "/srv/a, b.\nc"), TOO_MANY, "library: " + OVERLAP, OVERLAP + " more"];
  assert.strictEqual(t.run("JSON.stringify(words.map((w) => PFL_OVERLAP.test(w)))"), "[true,true,false,false,false]");
});

test("folders: an overlap shows a character that a path can hide", async () => {
  const t = await refused(["more2", "more1"], "library[1]", OVERLAP.replace("/home/user", "/home/\u202euser"));
  assert.deepStrictEqual(under(t).map((n) => n.textContent), [OVERLAP.replace("/home/user", "/home/\u27e6U+202E\u27e7user")]);
});

// --- the Mac share links wait like the block's other links ------------------------------------------------------------------

test("folders on a Mac: with an unsaved change the share links are off with the reason, and a click opens nothing", async () => {
  for (const [state, link] of [["not_shared", "Share this folder…"], ["pending", "Open VM folders"]]) {
    const opened = [];
    const t = await show(withFolders({ vmFoldersOn: true }));
    t.box.vmrpCheck = (path) => Promise.resolve({ state, folder: path });
    t.box.openSafetyHome = (home, ctx) => { opened.push([home, ctx.path]); };
    assert.strictEqual(t.box.pfvOpenBlock("library"), true);
    await settle();
    const button = () => entOf(t, "ops-scripts").all((n) => n.tag === "button")[0];
    assert.deepStrictEqual([button().getAttribute("aria-disabled"), button().getAttribute("title")], [null, null], state);
    button().click();
    assert.strictEqual(opened.length, 1, state);
    toggle(entOf(t, "sentry"), true);
    await settle();
    assert.strictEqual(button().textContent, link);
    assert.strictEqual(button().getAttribute("aria-disabled"), "true", state);
    assert.strictEqual(button().getAttribute("title"), "Save or discard the library change first");
    assert.strictEqual(button().disabled, false, "it keeps its focus and its reason");
    button().click();
    assert.strictEqual(opened.length, 1, state);
    toggle(entOf(t, "sentry"), false);
    await settle();
    assert.strictEqual(button().getAttribute("aria-disabled"), null, state);
  }
});

test("folders on a Mac: a share link that is off does not light up under the pointer", () => {
  // kit.css paints a ghost button that is off on hover, and the accent rule above turns its words: both need more weight here.
  assert.match(read("app.css"), /^ {4}\.lib-need \.btn\.vm-share-link\[aria-disabled="true"\]:hover \{ color: var\(--accent\); background: transparent; \}$/m);
});
