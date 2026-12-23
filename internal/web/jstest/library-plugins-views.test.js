"use strict";
// Library slice 2: Claude Code plugins in the project block (read and edit views, desktop and phone), in New session (the summary
// part, the Library row, the left-out lines and their amber word) and in the model (libCount, libReachValue, libProblems, mcpLineText).
// The fixtures follow one cause: the host
// status.acme.example of deploy-tools' server is not in infra-prod's websites. The DOM tests run the real scripts in a vm with no require,
// as the page runs them (the harness is pfv-library.test.js's for the project page and phoneeditor.js's for the phone).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { editorPage } = require("./phoneeditor.js");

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
  focus() {
    if (!["input", "select", "textarea", "button"].includes(this.tag) && !("tabindex" in this.attrs)) return;
    if (this.disabled) return;
    Node.focused = this;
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
  for (const f of ["accessmodel.js", "libraryupdates.js", "libraryplugins.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js", "keephosts.js", "invisiblechars.js", "camehome.js", "safetyhome.js", "keptview.js", "camehomepage.js", "profilepage.js", "pfv-workspace.js", "pfv-cloud.js", "pfv-advanced.js", "pfv-library.js", "pfv-new.js"]) {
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

// --- fixtures ---------------------------------------------------------------------------------------------------------
const base = (o) => Object.assign({ origin: "added", description: "", source: { type: "image" }, version: {}, scripts: 0, extra: [], on_in: [] }, o);
const plugin = (name, description, pl) => base({
  name, kind: "plugin", description, source: { type: "git", repo: "https://github.com/acme/ops-plugins", path: "plugins/" + name }, version: { label: "v2.3.0", tag: "v2.3.0" },
  plugin: Object.assign({ skills: 0, commands: 0, agents: 0, hooks: [], approves: false, mcp: [], lsp: 0, programs: [], runs: false, manifest: true }, pl),
});
const DEPLOY = plugin("deploy-tools", "Checks a release before it goes out and keeps a deploy log", { skills: 2, commands: 1, hooks: ["PostToolUse", "PreToolUse"], approves: true, runs: true, mcp: [{ name: "ci-status", host: "status.acme.example" }] });
const PRNOTES = plugin("pr-notes", "Write pull request notes from a diff", { skills: 1, commands: 1 });
const ENTRIES = [
  base({ name: "grafana", kind: "mcp", origin: "shipped", description: "Dashboards, metrics and logs from your Grafana", provider: "grafana", provider_label: "Grafana" }),
  base({ name: "pre-flight", kind: "skill", origin: "shipped", description: "Assess the risk of a production change before applying it" }),
  DEPLOY, PRNOTES,
];
const META_TOKENS = [{ name: "grafana", provider: "grafana", label: "Grafana", hosts: [{ host: "grafana.example.com", port: 443 }] }];
const PICKS = [{ kind: "mcp", name: "grafana" }, { kind: "skill", name: "pre-flight" }, { kind: "plugin", name: "deploy-tools" }];
const doc = (over) => Object.assign({ name: "infra-prod", bin: "claude", runtime: "box", default_cwd: "/home/agent/work", tokens: ["grafana"], library: PICKS.map((p) => Object.assign({}, p)), rev: "r1" }, over);
const row = (over) => Object.assign({ name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/agent/work", tokens: ["grafana"], binding_hosts: ["grafana.example.com"], library: PICKS }, over);
const WEBSITES = "status.acme.example is not in this project's websites, so a box cannot reach it.";

// --- L3a: the project block, read view -------------------------------------------------------------------------------------

test("L3a: the read view has a Plugins row after Skills, and the amber count sits under it when a plugin's server cannot be reached", async () => {
  const t = await show();
  assert.deepStrictEqual(arows(block(t, "library")), [["MCP", "grafana", []], ["Skills", "pre-flight", []], ["Plugins", "deploy-tools", ["1 needs attention"]]]);
});

test("L3a: a plugin whose server host the project lists, or that has no remote server, says nothing", async () => {
  let t = await show({ docs: { "infra-prod": doc({ egress_allow: ["status.acme.example"] }) } });
  assert.deepStrictEqual(arows(block(t, "library")).pop(), ["Plugins", "deploy-tools", []]);
  t = await show({ docs: { "infra-prod": doc({ library: [{ kind: "plugin", name: "pr-notes" }, { kind: "plugin", name: "deploy-tools" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["Plugins", "pr-notes, deploy-tools", ["1 needs attention"]]], "the count is of plugins, here the one with the problem");
  t = await show({ docs: { "infra-prod": doc({ library: [{ kind: "plugin", name: "pr-notes" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["Plugins", "pr-notes", []]]);
});

test("L3a: a plugin pick the library lacks counts as needing attention and still shows its name", async () => {
  const t = await show({ docs: { "infra-prod": doc({ library: [{ kind: "plugin", name: "gone-tools" }] }) } });
  assert.deepStrictEqual(arows(block(t, "library")), [["Plugins", "gone-tools", ["1 needs attention"]]]);
});

test("L3a: the MCP count and the Plugins count are told apart, each under its own row", async () => {
  const t = await show({ docs: { "infra-prod": doc({ tokens: ["grafana"], library: PICKS.concat([{ kind: "mcp", name: "gone-mcp" }]) }) } });
  assert.deepStrictEqual(arows(block(t, "library")).map((r) => [r[0], r[2]]), [["MCP", ["1 needs attention"]], ["Skills", []], ["Plugins", ["1 needs attention"]]]);
});

// --- L3b: the project block, edit view --------------------------------------------------------------------------------------

test("L3b: the form has a Plugins group after Skills: a tick per plugin, 'Claude Code plugin' and the description, the hooks chip", async () => {
  const t = await openEdit();
  const form = byCls(block(t, "library"), "pfv-form")[0];
  assert.deepStrictEqual(form.children.filter((n) => n.tag === "p").map((n) => n.textContent), ["MCP servers", "Skills", "Plugins"]);
  assert.deepStrictEqual(form.children.map((n) => n.className), ["lib-grp", "lib-list", "lib-grp", "lib-list", "lib-grp", "lib-list"]);
  const state = (e) => ({ on: tickOf(e).checked, desc: texts(e, "pfv-check-d")[0], chip: texts(e, "lib-chip") });
  assert.deepStrictEqual(state(entOf(t, "deploy-tools")), { on: true, desc: "Claude Code plugin · Checks a release before it goes out and keeps a deploy log" + "has hooks", chip: ["has hooks"] });
  assert.deepStrictEqual(state(entOf(t, "pr-notes")), { on: false, desc: "Claude Code plugin · Write pull request notes from a diff", chip: [] });
  assert.deepStrictEqual(classesOf(byCls(entOf(t, "deploy-tools"), "lib-chip")[0]), ["chip", "chip-needs", "lib-chip"]);
});

test("L3b: under the ticked plugin, 1a's Websites problem line for its remote server's host, with the Add to Websites link; an unticked one has none", async () => {
  const t = await openEdit();
  const need = (e) => byCls(e, "lib-need").map((n) => [n.textContent, n.all((x) => x.tag === "button").map((b) => b.textContent)]);
  assert.deepStrictEqual(need(entOf(t, "deploy-tools")), [[WEBSITES + " Add to Websites", ["Add to Websites"]]]);
  assert.deepStrictEqual(need(entOf(t, "pr-notes")), []);
  toggle(entOf(t, "pr-notes"), true);
  assert.deepStrictEqual(need(entOf(t, "pr-notes")), [], "a plugin with no remote server has no line");
  toggle(entOf(t, "deploy-tools"), false);
  assert.deepStrictEqual(need(entOf(t, "deploy-tools")), []);
  toggle(entOf(t, "deploy-tools"), true);
  assert.strictEqual(need(entOf(t, "deploy-tools")).length, 1);
});

test("L3b: Add to Websites under a plugin calls pfvAllowHost with the project and the server's host", async () => {
  const t = await openEdit();
  const allowed = [];
  t.box.pfvAllowHost = async (...a) => { allowed.push(a); return "added"; };
  byText(entOf(t, "deploy-tools"), "button", "Add to Websites")[0].onclick();
  assert.deepStrictEqual(allowed, [["infra-prod", "status.acme.example"]]);
});

test("L3b: with unsaved ticks the plugin's link waits with its reason, as every link of the block does", async () => {
  const t = await openEdit();
  toggle(entOf(t, "pr-notes"), true);
  const b = byText(entOf(t, "deploy-tools"), "button", "Add to Websites")[0];
  assert.strictEqual(b.getAttribute("aria-disabled"), "true");
  assert.strictEqual(b.getAttribute("title"), "Save or discard the library change first");
});

test("a plugin pick is saved with the others, in the one order (kind, then name), and an untick takes it away", async () => {
  const t = await openEdit();
  toggle(entOf(t, "pr-notes"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[0].library, [{ kind: "mcp", name: "grafana" }, { kind: "plugin", name: "deploy-tools" }, { kind: "plugin", name: "pr-notes" }, { kind: "skill", name: "pre-flight" }]);
  assert.strictEqual(t.box.pfvOpenBlock("library"), true);
  toggle(entOf(t, "deploy-tools"), false);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.deepStrictEqual(t.box.puts[1].library.filter((p) => p.kind === "plugin"), [{ kind: "plugin", name: "pr-notes" }]);
});

test("saving another block keeps a plugin pick as stored", async () => {
  const t = await show();
  const out = t.box.pfvMergeBlock(t.run("pfvState.doc"), "login", { account: "" });
  assert.deepStrictEqual(out.library, PICKS);
});

test("a plugin pick the library lacks is drawn ticked with 'Not in the library.' and Save keeps it", async () => {
  const t = await openEdit({ docs: { "infra-prod": doc({ library: PICKS.concat([{ kind: "plugin", name: "gone-tools" }]) }) } });
  const e = entOf(t, "gone-tools");
  assert.ok(e, "the pick has a row");
  assert.strictEqual(tickOf(e).checked, true);
  assert.deepStrictEqual(texts(e, "lib-need"), ["Not in the library."]);
  toggle(entOf(t, "pr-notes"), true);
  assert.strictEqual(await t.box.pfvSaveBlock("library"), true);
  assert.ok(t.box.puts[0].library.some((p) => p.kind === "plugin" && p.name === "gone-tools"));
});

test("a library with no plugin draws no Plugins group", async () => {
  const t = await openEdit({ libEntries: ENTRIES.filter((e) => e.kind !== "plugin"), docs: { "infra-prod": doc({ library: PICKS.slice(0, 2) }) } });
  assert.deepStrictEqual(byCls(block(t, "library"), "lib-grp").map((n) => n.textContent), ["MCP servers", "Skills"]);
});

test("switching to Host lists the plugin picks in the confirm's removals", () => {
  const { pfvHostRemovals } = require("../static/profileedit.js");
  const out = pfvHostRemovals(doc());
  const lib = out.find((r) => /librar/i.test(r.kind));
  assert.ok(lib, JSON.stringify(out));
  assert.deepStrictEqual(lib.names, ["grafana", "pre-flight", "deploy-tools"]);
});

// --- PL1: the phone's project form -------------------------------------------------------------------------------------------

const PPROFILES = [{ name: "work", editable: true, runtime: "box", binding_hosts: ["grafana.example.com"] }];
const PSTORED = {
  work: { name: "work", bin: "claude", runtime: "box", base: "inherit", editable: true, rev: "r1", tokens: ["grafana"], library: PICKS.map((p) => Object.assign({}, p)) },
};
function phone(over) {
  const o = over || {};
  const p = editorPage({ stored: o.stored || PSTORED, profiles: PPROFILES });
  p.box.stEntries = META_TOKENS;
  p.box.pfvRegisterEditor = () => {};
  const apiBefore = p.box.api;
  p.box.api = async (u, op) => (u === "/api/library" ? { entries: o.entries || ENTRIES } : apiBefore(u, op));
  // The page loads libraryupdates.js and libraryplugins.js before librarymodel.js, whose plugin row words (P2, P25) come from them by bare name.
  for (const f of ["libraryupdates.js", "libraryplugins.js", "pfv-library.js"]) new vm.Script(read(f), { filename: f }).runInContext(p.ctx);
  return p;
}
const prows = (p) => {
  const out = [];
  for (const n of p.$("pf-lib-list").children) {
    if (n.tag === "label") {
      const cb = n.querySelector("input");
      const t = n.querySelector(".pf-st-text");
      const chip = t.querySelector(".chip");
      const line = t.querySelector(".lib-need");
      out.push((cb.checked ? "[x] " : "[ ] ") + t.children[0].textContent + (chip ? " {" + chip.textContent + "}" : "") + (line ? " -- " + line.textContent : ""));
    } else if (!n.className.split(" ").includes("pf-lib-toks")) out.push((n.className.split(" ").includes("pf-st-group") ? "# " : "? ") + n.textContent);
  }
  return out;
};
const byClsAll = (root, cls) => root.querySelectorAll("." + cls);
const plib = (p) => JSON.parse(JSON.stringify(p.run("readForm()").library));
const prow = (p, name) => p.$("pf-lib-list").children.filter((l) => l.tag === "label").find((l) => l.querySelector(".pf-st-text").children[0].textContent === name);
const ptick = (p, name, on) => { const cb = prow(p, name).querySelector("input"); cb.checked = on; cb.dispatchEvent({ type: "change" }); };

test("PL1: the phone form draws a Plugins group after Skills: names, the chip inline, the problem line without a link, no sub-line", async () => {
  const p = phone();
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(prows(p), [
    "# MCP servers", "[x] grafana", "# Skills", "[x] pre-flight",
    "# Plugins", "[x] deploy-tools {has hooks} -- status.acme.example is not in this project's websites.", "[ ] pr-notes",
  ]);
  const t = prow(p, "deploy-tools").querySelector(".pf-st-text");
  assert.strictEqual(t.querySelectorAll("a, button, select").length, 0, "no link and no select on the phone");
  assert.ok(!/Claude Code plugin/.test(prow(p, "pr-notes").textContent), "no sub-line");
});

test("PL1: the problem line follows the tick, and a plugin tick is saved with the form", async () => {
  const p = phone();
  p.open("work");
  await p.flush();
  ptick(p, "deploy-tools", false);
  assert.ok(!/websites/.test(prows(p).join("\n")), prows(p).join("\n"));
  ptick(p, "deploy-tools", true);
  assert.ok(/websites/.test(prows(p).join("\n")));
  ptick(p, "pr-notes", true);
  assert.deepStrictEqual(plib(p), [{ kind: "mcp", name: "grafana" }, { kind: "plugin", name: "deploy-tools" }, { kind: "plugin", name: "pr-notes" }, { kind: "skill", name: "pre-flight" }]);
});

test("PL1: a plugin with two unreachable hosts has one line each (a block span per line), kept in place as ticks change", async () => {
  const two = plugin("deploy-tools", "Checks a release", { hooks: ["PreToolUse"], mcp: [{ name: "ci-status", host: "status.acme.example" }, { name: "logs", host: "logs.acme.example" }, { name: "dup", host: "logs.acme.example" }] });
  const p = phone({ entries: ENTRIES.filter((e) => e.name !== "deploy-tools").concat([two]) });
  p.open("work");
  await p.flush();
  const lines = () => byClsAll(prow(p, "deploy-tools"), "lib-need").map((n) => n.textContent);
  assert.deepStrictEqual(lines(), ["status.acme.example is not in this project's websites.", "logs.acme.example is not in this project's websites."]);
  ptick(p, "deploy-tools", false);
  assert.deepStrictEqual(lines(), []);
  ptick(p, "deploy-tools", true);
  assert.strictEqual(lines().length, 2);
});

test("PL1: a plugin pick is kept when the form is saved without touching it, and one the library lacks is drawn ticked", async () => {
  let p = phone();
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(plib(p).filter((q) => q.kind === "plugin"), [{ kind: "plugin", name: "deploy-tools" }]);
  p = phone({ stored: { work: Object.assign({}, PSTORED.work, { library: [{ kind: "plugin", name: "gone-tools" }] }) } });
  p.open("work");
  await p.flush();
  assert.deepStrictEqual(prows(p), ["# MCP servers", "[ ] grafana", "# Skills", "[ ] pre-flight", "# Plugins", "[ ] deploy-tools {has hooks}", "[ ] pr-notes", "[x] gone-tools -- Not in the library."]);
  assert.deepStrictEqual(plib(p), [{ kind: "plugin", name: "gone-tools" }]);
});

// --- the model, with require -------------------------------------------------------------------------------------------------

const LM = require("../static/librarymodel.js");
const AM = require("../static/accessmodel.js");
const SP = require("../static/spawnpreview.js");
const PV = require("../static/profileview.js");

test("P28: libCount adds the plugin part last, singular or plural, from a count or a list; no plugin changes nothing", () => {
  assert.strictEqual(LM.libCount(1, 2, 1), "library: 1 MCP server, 2 skills, 1 plugin");
  assert.strictEqual(LM.libCount(["a"], ["b", "c"], ["deploy-tools", "pr-notes"]), "library: 1 MCP server, 2 skills, 2 plugins");
  assert.strictEqual(LM.libCount(0, 0, 1), "library: 1 plugin");
  assert.strictEqual(LM.libCount(0, 0, 0), "");
  assert.strictEqual(LM.libCount(1, 2), "library: 1 MCP server, 2 skills");
  assert.strictEqual(LM.libCount(1, 0, []), "library: 1 MCP server");
});

test("P29: libReachValue adds Plugins after Skills, names joined by commas", () => {
  assert.strictEqual(LM.libReachValue(["grafana"], ["incident-notes", "terraform-review"], ["deploy-tools"]), "MCP grafana · Skills incident-notes, terraform-review · Plugins deploy-tools");
  assert.strictEqual(LM.libReachValue([], [], ["deploy-tools", "pr-notes"]), "Plugins deploy-tools, pr-notes");
  assert.strictEqual(LM.libReachValue(["grafana"], [], []), "MCP grafana");
  assert.strictEqual(LM.libReachValue([], [], []), "");
});

test("libProblems for a plugin: one 1a Websites line per distinct host of its remote servers, by the rule of a url entry", () => {
  const draft = (over) => Object.assign({ tokens: ["grafana"], egress_allow: [], binding_hosts: [], tokens_chosen: [] }, over);
  const two = plugin("two", "", { mcp: [{ name: "a", host: "a.acme.example" }, { name: "b", host: "a.acme.example" }, { name: "c", host: "c.acme.example" }, { name: "local" }] });
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft(), META_TOKENS), [{ code: "not_allowed", host: "status.acme.example", text: WEBSITES, action: "Add to Websites" }]);
  assert.deepStrictEqual(LM.libProblems(two, draft(), []).map((p) => p.host), ["a.acme.example", "c.acme.example"]);
  // Listed, reached through a bound token, or reached through a binding: no line.
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft({ egress_allow: ["status.acme.example"] }), []), []);
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft({ egress_allow: ["*.acme.example"] }), []), []);
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft({ binding_hosts: ["status.acme.example"] }), []), []);
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft(), [{ name: "grafana", hosts: [{ host: "status.acme.example", port: 443 }] }]), []);
  // A project that holds no credential is not limited, as for a url entry.
  assert.deepStrictEqual(LM.libProblems(DEPLOY, draft({ tokens: [] }), []), []);
  // A server Go already left out says why on its own; it makes no Websites line. No server: none.
  const out = plugin("out", "", { mcp: [{ name: "x", host: "x.acme.example", left_out: "uses http; a box connects over https only" }] });
  assert.deepStrictEqual(LM.libProblems(out, draft(), []), []);
  assert.deepStrictEqual(LM.libProblems(PRNOTES, draft(), []), []);
  assert.deepStrictEqual(LM.libProblems({ kind: "plugin", name: "bare" }, draft(), []), []);
});

test("a plugin entry has no token group and no token candidates", () => {
  assert.strictEqual(LM.libTokenGroup(DEPLOY, { tokens: ["grafana"], tokens_chosen: [] }, META_TOKENS), null);
  assert.deepStrictEqual(LM.libTokenCands(DEPLOY, { tokens: ["grafana"] }, META_TOKENS), []);
});

test("pfvLibPicks keeps a plugin pick, once, with no tokens", () => {
  assert.deepStrictEqual(PV.pfvLibPicks([{ kind: "plugin", name: "deploy-tools", tokens: ["x"] }, { kind: "plugin", name: "deploy-tools" }, { kind: "widget", name: "w" }, { kind: "mcp", name: "grafana" }]),
    [{ kind: "plugin", name: "deploy-tools" }, { kind: "mcp", name: "grafana" }]);
});

test("pfvReadView: the Plugins row follows Skills; the count of a plugin sits under it, never under the MCP or Skills row", () => {
  const blk = PV.pfvReadView({ view: row(), doc: doc(), library: { entries: ENTRIES, tokens: META_TOKENS } }).blocks.find((b) => b.id === "library");
  assert.deepStrictEqual(blk.rows, [{ kind: "MCP", line: "grafana", attn: "" }, { kind: "Skills", line: "pre-flight", attn: "" }, { kind: "Plugins", line: "deploy-tools", attn: "1 needs attention" }]);
  assert.strictEqual(blk.count, 3);
});

// --- P27, P30: the left-out lines -----------------------------------------------------------------------------------------------

test("a plugin server over the name cap reads '<plugin>/<server> — name too long' (P40), never the token's 'rename the token'; the page keeps no copy of Go's naming rule", () => {
  const long = "ci-status-with-a-name-that-is-far-too-long-for-a-server";
  const items = [{ name: "deploy-tools/" + long, entry: "deploy-tools", kind: "plugin", code: "name_too_long" }];
  const lines = AM.mcpLeftOutLines(AM.pluginLeftOutItems(items), null, "").lines.map((l) => l.text);
  assert.deepStrictEqual(lines, ["deploy-tools/" + long + " — name too long"]);
  // A server of a token entry keeps its own words.
  assert.strictEqual(AM.mcpLineText({ name: "sentry-x", code: "name_too_long" }, false), "sentry-x — name too long, rename the token");
});

// One case per closed code Go gives a plugin server left out when the picks are resolved (compose_plugin.go pluginDropCode): the line is
// "<plugin>/<server> — <words for the code>" (P27) from the code, the host and the port; the preview sends no reason.
test("P27: a plugin server's line is worded by its code, one case per code", () => {
  const line = (over) => {
    const items = AM.pluginLeftOutItems([Object.assign({ name: "deploy-tools/ci", entry: "deploy-tools", kind: "plugin" }, over)]);
    return AM.mcpLeftOutLines(items, null, "").lines[0].text;
  };
  const P = "deploy-tools/ci — ";
  assert.strictEqual(line({ code: "http", host: "mcp.example.com" }), P + "uses http; a box connects over https only");
  assert.strictEqual(line({ code: "port", host: "mcp.example.com", port: 9443 }), P + "mcp.example.com uses port 9443; a box connects on port 443 only");
  assert.strictEqual(line({ code: "local", host: "10.0.0.1", port: 443 }), P + "10.0.0.1 is a local or IP address; a box cannot reach it");
  assert.strictEqual(line({ code: "bad_url" }), P + "its url is not valid");
  assert.strictEqual(line({ code: "plugin_token", host: "mcp.example.com" }), P + "needs a token for mcp.example.com; add it on its own in the Library");
  assert.strictEqual(line({ code: "plugin_token" }), P + "needs a token");
  assert.strictEqual(line({ code: "unresolved_var", host: "mcp.example.com" }), P + "uses ${VAR} substitution; a boxed session has a curated environment where that variable is absent; add it on its own in the Library");
  assert.strictEqual(line({ code: "unresolved_var" }), P + "uses ${VAR} substitution; a boxed session has a curated environment where that variable is absent");
  assert.strictEqual(line({ code: "image" }), P + "not available in this box");
  assert.strictEqual(line({ code: "name_too_long" }), P + "name too long");
  assert.strictEqual(line({ code: "plugin_server" }), P + "not available in this box", "the fallback");
  assert.strictEqual(line({ code: "a_code_of_a_newer_server" }), P + "not available in this box");
});

test("plugin_server and a whole plugin left out read 'not available in this box'; a compose-time drop of a plugin's server is named <plugin>/<server>", () => {
  const items = [
    { name: "deploy-tools/ci-status", entry: "deploy-tools", kind: "plugin", code: "plugin_server" },
    { name: "other", entry: "other", kind: "plugin", code: "not_in_box" },
    { name: "plugin_deploy-tools_ci-status", entry: "deploy-tools", kind: "mcp", code: "not_allowed", host: "status.acme.example", port: 443, plugin: true },
    { name: "plugin_acme_run", entry: "acme", kind: "mcp", code: "image", plugin: true },
    { name: "plugin_acme_run", entry: "other", kind: "mcp", code: "image" },
    { name: "grafana", entry: "grafana", kind: "mcp", code: "credential" },
    { name: "tf", entry: "tf", kind: "skill", code: "host_skill" },
  ];
  const got = AM.mcpLeftOutLines(AM.pluginLeftOutItems(items), null, "").lines.map((l) => l.text);
  assert.deepStrictEqual(got, [
    "deploy-tools/ci-status — not available in this box",
    "other — not available in this box",
    "deploy-tools/ci-status — status.acme.example is not allowed",
    "acme/run — not available in this box",
  ]);
});

test("P30: pluginLeftOutWord counts lines, and says parts", () => {
  assert.strictEqual(AM.pluginLeftOutWord(1), "1 plugin part left out");
  assert.strictEqual(AM.pluginLeftOutWord(3), "3 plugin parts left out");
  assert.strictEqual(AM.skillLeftOutWord(1), "1 skill left out", "the skill word is unchanged");
});

// --- L4, PL2: New session -------------------------------------------------------------------------------------------------------

const PROFILE = { name: "infra-prod", runtime: "box", runtime_asked: "box", bin: "claude", aws_connections: [], tokens: ["grafana"], network: "allowlist", editable: true };
const METAS = { aws_connections: [], static_tokens: [{ name: "grafana", hosts: [{ host: "grafana.example.com", port: 443 }] }] };
const L4 = {
  mcp: [{ name: "grafana", entry: "grafana" }],
  skills: ["incident-notes", "terraform-review"], plugins: ["deploy-tools"],
  left_out: [{ name: "deploy-tools/ci-status", entry: "deploy-tools", kind: "plugin", code: "not_allowed", host: "status.acme.example", port: 443 }],
};
const reach = (library) => ({ tier: "box", profile: PROFILE, meta: METAS, cwd: "~/infra", mcpRows: SP.reachLeftOut([], library), library });
const said = (parts) => parts.map((p) => p.t);
const rowOf = (rows, id) => rows.find((r) => r.id === id);

test("L4: the summary says 'library: 1 MCP server, 2 skills, 1 plugin' and, in amber, '1 plugin part left out'", () => {
  const parts = SP.reachSummary(reach(L4));
  const texts = said(parts);
  assert.ok(texts.includes("library: 1 MCP server, 2 skills, 1 plugin"), JSON.stringify(texts));
  assert.strictEqual(texts[texts.length - 1], "1 plugin part left out");
  assert.strictEqual(parts[parts.length - 1].tone, "warn");
  assert.ok(!texts.some((t) => /MCP server.* left out/.test(t)), "a plugin line is not an MCP row");
});

test("L4: the Library row names the plugins and holds the left-out line under it; the MCP row does not appear", () => {
  const rows = SP.reachRows(reach(L4));
  const lib = rowOf(rows, "library");
  assert.strictEqual(lib.v, "MCP grafana · Skills incident-notes, terraform-review · Plugins deploy-tools");
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.text), ["deploy-tools/ci-status — status.acme.example is not allowed"]);
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.allow), [false], "never an Allow, as for a skill line");
  assert.strictEqual(rowOf(rows, "mcp"), undefined);
});

test("P28 and the plugin's servers: a loaded server a plugin brings is not counted as an MCP server, nor named on the MCP part", () => {
  const library = {
    mcp: [{ name: "grafana", entry: "grafana" }, { name: "plugin_deploy-tools_ci", entry: "deploy-tools", plugin: true }],
    skills: [], plugins: ["deploy-tools"], left_out: [],
  };
  assert.ok(said(SP.reachSummary(reach(library))).includes("library: 1 MCP server, 1 plugin"));
  assert.strictEqual(rowOf(SP.reachRows(reach(library)), "library").v, "MCP grafana · Plugins deploy-tools");
  // A plugin whose servers are the only ones: no MCP part at all.
  const only = { mcp: [{ name: "plugin_deploy-tools_ci", entry: "deploy-tools", plugin: true }], skills: [], plugins: ["deploy-tools"], left_out: [] };
  assert.ok(said(SP.reachSummary(reach(only))).includes("library: 1 plugin"));
  assert.strictEqual(rowOf(SP.reachRows(reach(only)), "library").v, "Plugins deploy-tools");
});

test("skill lines and plugin lines are counted apart: '1 skill left out' then '2 plugin parts left out', all lines under the Library row", () => {
  const library = {
    mcp: [], skills: [], plugins: ["deploy-tools"],
    left_out: [
      { name: "tf", entry: "tf", kind: "skill", code: "host_skill" },
      { name: "deploy-tools/ci-status", entry: "deploy-tools", kind: "plugin", code: "plugin_server" },
      { name: "plugin_deploy-tools_docs", entry: "deploy-tools", kind: "mcp", code: "not_allowed", host: "docs.acme.example", port: 443, plugin: true },
    ],
  };
  const texts = said(SP.reachSummary(reach(library)));
  assert.deepStrictEqual(texts.slice(-2), ["1 skill left out", "2 plugin parts left out"]);
  const lib = rowOf(SP.reachRows(reach(library)), "library");
  assert.deepStrictEqual(lib.libLines.lines.map((l) => l.text), [
    "tf — your own Claude setup has a skill with this name",
    "deploy-tools/ci-status — not available in this box",
    "deploy-tools/docs — docs.acme.example is not allowed",
  ]);
});

test("a project's own MCP left-out rows are not touched by plugin lines: the plugin's server never makes an MCP row or an Allow", () => {
  const rows = SP.reachLeftOut([], { mcp: [], left_out: [
    { name: "plugin_deploy-tools_ci-status", entry: "deploy-tools", kind: "mcp", code: "not_allowed", host: "status.acme.example", port: 443, allowable: true, plugin: true },
    { name: "deploy-tools/x", entry: "deploy-tools", kind: "plugin", code: "plugin_server" },
    { name: "sentry", entry: "sentry", kind: "mcp", code: "credential", provider: "Sentry" },
  ] });
  assert.deepStrictEqual(rows.map((r) => r.name), ["sentry"]);
});

test("a preview with only plugin lines left out still draws the Library row; an empty one draws none", () => {
  const onlyLeft = { mcp: [], skills: [], plugins: [], left_out: [{ name: "other", entry: "other", kind: "plugin", code: "not_in_box" }] };
  const row = rowOf(SP.reachRows(reach(onlyLeft)), "library");
  assert.strictEqual(row.v, "");
  assert.deepStrictEqual(row.libLines.lines.map((l) => l.text), ["other — not available in this box"]);
  assert.strictEqual(rowOf(SP.reachRows(reach({ mcp: [], skills: [], plugins: [], left_out: [] })), "library"), undefined);
});

// --- the words, one place each; no require, as the page runs them ---------------------------------------------------------------

test("(vm, no require) the plugin functions work as page globals and read each other by bare name", () => {
  const ctx = vm.createContext({ pfvRegisterEditor: () => {} });
  for (const f of ["accessmodel.js", "libraryupdates.js", "libraryplugins.js", "librarymodel.js", "spawnpreview.js", "profileview.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const run = (code) => JSON.parse(vm.runInContext("JSON.stringify(" + code + ")", ctx));
  assert.strictEqual(run("libCount(1, 2, 1)"), "library: 1 MCP server, 2 skills, 1 plugin");
  assert.strictEqual(run('libReachValue(["a"], [], ["p"])'), "MCP a · Plugins p");
  assert.strictEqual(run("pluginLeftOutWord(2)"), "2 plugin parts left out");
  const sum = run('reachSummary({ tier: "box", profile: { name: "p" }, library: { mcp: [], skills: [], plugins: ["deploy-tools"], left_out: [{ kind: "plugin", name: "deploy-tools/x", entry: "deploy-tools", code: "plugin_server" }] } }).map((p) => p.t)');
  assert.deepStrictEqual(sum.slice(-2), ["library: 1 plugin", "1 plugin part left out"]);
  const probs = run('libProblems({ kind: "plugin", name: "d", plugin: { mcp: [{ name: "s", host: "h.example" }] } }, { tokens: ["t"] }, [])');
  assert.strictEqual(probs[0].code, "not_allowed");
  assert.deepStrictEqual(run('pfvLibPicks([{ kind: "plugin", name: "d" }])'), [{ kind: "plugin", name: "d" }]);
});
