"use strict";
// profilepage.js: the desktop profile overview page (spec 5.1-5.4). It draws
// profileview.js's read model and owns the nav list, the header actions and
// Delete. The repo has no jsdom, so the page runs against a minimal fake DOM
// (as activitytab.test.js and credentials-dom.test.js do), with the real model
// scripts loaded beside it and the app.js globals it calls stubbed.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const APP = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
// A top-level function of app.js (not exported: app.js is the page itself), as source,
// so the page script runs against the real buildSeg / optApplies and not a copy of them.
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

const view = (name, over) => Object.assign({ name, editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true }, over);
const PROFILES = [
  view("claude", { editable: false, source: "config", runtime: "host" }),
  view("aws-ops", { default_cwd: "/home/you/work/payments-api", aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod"], network: "allowlist" }),
  view("infra-terraform"),
  view("runbook-host", { runtime: "host", default_cwd: "/home/you/runbooks" }),
];
const DOCS = {
  claude: { name: "claude", bin: "claude", runtime: "host" },
  "aws-ops": { name: "aws-ops", bin: "claude", runtime: "box", default_cwd: "/home/you/work/payments-api", options: { model: "claude-opus-5-5", effort: "high" }, rev: "r1" },
  "infra-terraform": { name: "infra-terraform", bin: "claude", runtime: "box", rev: "r2" },
  "runbook-host": { name: "runbook-host", bin: "claude", runtime: "host", default_cwd: "/home/you/runbooks", rev: "r3" },
};
const OPTION_DEFS = [
  { key: "model", label: "Model", type: "enum", choices: ["claude-opus-5-5", "claude-opus-5", "claude-sonnet-5"], bins: ["claude"] },
  { key: "effort", label: "Effort", type: "enum", choices: ["low", "medium", "high", "xhigh", "max"], bins: ["claude"] },
  { key: "skip_permissions", label: "Bypass permissions", type: "bool", bins: ["claude"] },
];

const ACCT = require("../static/accounts.js");
const PENDING = require("../static/pending.js");
// The page's pinned profile schema (app.js pfSchema), pinned like /api/meta does.
const SCHEMA = () => { const p = require("../static/profileform.js").schemaPin(); p.pin("sch-1"); return p; };
// An api() failure as app.js throws it: the sentence, the status and code, the parsed body.
const apiErr = (status, body) => Object.assign(new Error(body.error || "failed"), { status, code: body.code || "", body });

// The workspace picker (wspicker.js) has its own tests; here the Workspace editor is driven through a stand-in
// that records how it was built and lets a test do what the user does (pick, type, focus).
function stubPickers() {
  const made = [];
  const factory = (opts) => {
    const p = { opts, v: "", destroyed: false, opened: 0 };
    p.value = () => p.v;
    p.set = (x) => { p.v = x || ""; opts.input.value = p.v; };
    p.open = () => { p.opened++; p.shown = true; };
    p.close = () => { p.shown = false; };
    p.isOpen = () => p.shown === true;
    p.destroy = () => { p.destroyed = true; };
    p.pick = (x) => { p.v = x; opts.input.value = x; opts.onPick(x); };
    p.type = (x) => { opts.input.value = x; if (x.startsWith("/")) { p.v = x; opts.onPick(x); } else if (x === "") { p.v = ""; opts.onPick(""); } };
    // The real picker opens its list on focus unless asked not to (openOnFocus).
    opts.input.addEventListener("focus", () => { if (!opts.openOnFocus || opts.openOnFocus()) p.opened++; });
    made.push(p);
    return p;
  };
  return { made, factory };
}

// One page: the real model scripts, profilepage.js, and stand-ins for what app.js owns.
function page(over) {
  const calls = [];
  const els = {
    "pf-navlist": new Node("div"), "pfv-in": new Node("div"), "settings-modal": new Node("dialog"),
  };
  els["settings-modal"].classList.add("as-page");
  const doc = {
    createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t), createTextNode: (t) => new Text(t),
    // A line the page drew (the Came home count is painted in place) is found inside the page root.
    getElementById: (id) => els[id] || els["pfv-in"].all((n) => n.id === id)[0] || null,
    // keptview.js finds its sections on the page by their class.
    querySelectorAll: (sel) => els["pfv-in"].all((n) => n.className.split(/\s+/).includes(sel.slice(1))),
    // What the page listens for on the document (a click anywhere else closes the header menu and the "+ Add" picker).
    listeners: {}, addEventListener(ev, fn) { (doc.listeners[ev] = doc.listeners[ev] || []).push(fn); },
    get activeElement() { return Node.focused || null; },
  };
  Node.focused = null;
  const pk = stubPickers();
  const box = Object.assign({
    document: doc, console, Promise, JSON, Date, Math, Array, Object, Set, String, Number, setTimeout, clearTimeout,
    window: { HOME_DIR: "/home/you" }, cloneUnavailable: "", createWsPicker: pk.factory, pickers: pk.made, pageLeaveHook: null,
    profiles: PROFILES.slice(), profilesLoaded: true, selectedProfile: "", metaLoaded: true,
    boxRuntime: "runc", boxUnavailableReason: "", bundleImports: true, optionDefs: OPTION_DEFS,
    accountsCache: [{ name: "work" }], acctChoices: ACCT.acctChoices, acctCanonical: ACCT.acctCanonical, acctPickerValue: ACCT.acctPickerValue, ACCT_DEFAULT: ACCT.ACCT_DEFAULT,
    withPending: PENDING.withPending, vmChecks: [], countGets: 0, repos: [], currentPage: () => "settings-modal", openedHome: [], choices: [], toasts: [], copied: [], pfSchema: SCHEMA(), docs: {}, puts: [], posts: [], asked: [], revN: 1, keepPosts: [], keepReply: { hosts: [], history: true, truncated: false }, wsCheckGets: [], estimates: [], loGets: [],
    awscEntries: [{ name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" }, { name: "staging-read", account_id: "111111111111", region: "eu-west-1" }],
    stEntries: [{ name: "grafana-prod", prod: true, env: ["GRAFANA_SERVICE_ACCOUNT_TOKEN"], hosts: [{ host: "grafana.acme.example.com", port: 443 }] }],
    pfCredsView: { store: { initialized: true, locked: false }, aws: [] },
    secretSources: [],
    ghApps: ["acme-app"], refreshCredLists: async () => { calls.push("refreshCredLists"); },
    awsErrText: (e) => "aws: " + e.message,
    CRED_D4: "The agent will be able to change this AWS account: create, modify and delete resources.",
    CRED_D4_REMEDY: "Use a role without write access as the base and put this one under Elevate.",
    api: async (p, opt) => {
      const method = (opt && opt.method) || "GET";
      // What boxes keep for the profile (keptview.js): nothing here, and not a call these tests count.
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/kept$/.test(p)) return { stores: [] };
      // Where a Host project's keys are also set (pfv-leftover.js): the test's own answer (nothing by default), and not a call these tests count.
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/leftovers$/.test(p)) {
        box.loGets.push(p);
        return box.leftovers ? box.leftovers(p) : { found: [], server: [], unread: [], capped: false };
      }
      // How many branches came home (camehomepage.js): the test's own answer, and not a call these tests count.
      if (method === "GET" && p === "/api/came-home") { box.countGets++; return { repos: box.repos }; }
      // The folder check (the Folder block's "· git repo"): the test's own answer, null unless it gives one, and not a call these tests count.
      if (method === "GET" && p.startsWith("/api/workspace/check?")) { box.wsCheckGets.push(p); return box.wsCheck ? box.wsCheck(p) : null; }
      // The box VM's answer for a readable path (#428): the test's own, an error when it gives none, and not a call these tests count.
      if (method === "GET" && p.startsWith("/api/vm-folders/check?")) { box.vmChecks.push(decodeURIComponent(p.split("path=")[1])); if (!box.vmCheck) throw new Error("no check"); return box.vmCheck(decodeURIComponent(p.split("path=")[1])); }
      // The copy location's free-space estimate (the box VM's #383 answer): the test's own, and not a call these tests count.
      if (method === "POST" && p === "/api/clone/estimate") { box.estimates.push(JSON.parse(opt.body)); return box.estimateReply || {}; }
      // What the project's box reached (keephosts.js): the test's own answer (none to keep by default), and not a call these tests count.
      if (method === "POST" && /^\/api\/profiles\/[^/]+\/keep-hosts$/.test(p)) {
        box.keepPosts.push({ path: p, body: JSON.parse(opt.body) });
        if (box.keepFail) throw box.keepFail;
        return box.keepReply;
      }
      calls.push(method + " " + p);
      if (box.apiFail) throw box.apiFail;
      const m = /^\/api\/profiles\/([^/]+)$/.exec(p);
      const name = m ? decodeURIComponent(m[1]) : "";
      if (m && method === "GET") {
        if (box.getFail) throw box.getFail;
        return box.docs[name] || DOCS[name];
      }
      if (!m && p === "/api/profiles" && method === "POST") {
        const body = JSON.parse(opt.body);
        box.posts.push(body);
        if (box.postFail) throw box.postFail;
        // What the server keeps and lists: the profile with a revision, and a row of the list for it (a runtime profile is editable).
        const kept = Object.assign({}, body, { rev: "r" + (++box.revN) + "0" });
        delete kept.schema;
        box.docs[body.name] = kept;
        const row = box.rowFor ? box.rowFor(kept) : view(body.name, { runtime: kept.runtime || "box", default_cwd: kept.default_cwd, clone_of: kept.clone_of });
        if (!box.rowFor) {
          for (const k of ["aws_connections", "tokens", "context_paths", "egress_allow"]) if (kept[k]) row[k] = kept[k];
          if (kept.aws_connections || kept.tokens) row.network = "allowlist";
        }
        box.profiles = box.profiles.concat([row]);
        return Object.assign({ name: body.name, rev: kept.rev }, box.postReply);
      }
      if (m && method === "PUT") {
        const body = JSON.parse(opt.body);
        box.puts.push(body);
        if (box.putFail) throw box.putFail;
        // What the server keeps: the profile with a new revision, and no schema key.
        const kept = Object.assign({}, body, { rev: "r" + (++box.revN) + "0" });
        delete kept.schema;
        box.docs[name] = kept;
        return Object.assign({ rev: kept.rev }, box.putReply);
      }
      return null;
    },
    openSettings: (tab) => { calls.push("openSettings:" + tab); },
    loadProfiles: async () => { calls.push("loadProfiles"); box.profiles = box.profiles.filter((p) => !box.gone || p.name !== box.gone); return true; },
    refreshProfilesQuiet: async () => { calls.push("GET /api/profiles"); },
    askChoice: async (o) => { box.choices.push(o); return box.choiceAnswer || "confirm"; },
    askConfirm: async (o) => { calls.push("confirm:" + o.title + ":" + (o.danger ? "danger" : "")); box.asked.push(o); return box.confirmAnswer !== false; },
    openSpawnDialog: (n) => { calls.push("spawn:" + n); },
    setDialogError: (id, m) => { calls.push("error:" + m); },
    // settingshead.js settingsEscButton closes the page through it (shell.js).
    closeDialogFromUI: (id) => { calls.push("close:" + id); },
    showToast: (m, o) => { box.toasts.push([m, o && o.error ? "error" : ""]); },
    copyText: (t, done) => { box.copied.push(t); done(true); },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "kitmenu.js", "fsops.js", "handbackmodel.js", "workhome.js", "workmode.js", "sessionrow.js", "spawnpreview.js", "spawnform.js", "boxlogin.js", "tier.js", "profileform.js", "tierpick.js", "copydialog.js", "vmfolders.js", "importsmodel.js", "envrows.js", "profileview.js", "profileedit.js", "settingshead.js", "oneclick.js", "desk.js"]) {
    new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  }
  for (const fn of ["buildSeg", "optApplies"]) new vm.Script(appFn(fn), { filename: "app.js:" + fn }).runInContext(ctx);
  for (const f of ["accessmodel.js", "librarymodel.js", "keephosts.js", "invisiblechars.js", "camehome.js", "safetyhome.js", "keptview.js", "camehomepage.js", "profilepage.js", "pfv-workspace.js", "pfv-leftover.js", "pfv-cloud.js", "pfv-advanced.js", "pfv-new.js", "appsmodel.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  // The Came home page itself has its own tests (camehomepage.test.js); here a link to it records where it goes.
  box.openCameHome = (name, o) => { box.openedHome.push([name, (o && o.at) || ""]); return true; };
  return { box, els, calls, doc, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const LOCK = "this project is set to never run on Host";
const lockedInfra = () => PROFILES.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { box_only: true, host_block: LOCK }) : p));

// openTemplates: the nav's Templates fold, opened as the user does.
const foldOf = (t) => byCls(t.els["pf-navlist"], "pfv-nh")[0];
const openTemplates = (t) => { if (foldOf(t) && foldOf(t).getAttribute("aria-expanded") === "false") foldOf(t).click(); };
const navOrder = (t) => t.els["pf-navlist"].children.map((c) => (hasCls("pfv-ni-add")(c) ? c.textContent : hasCls("pfv-nh")(c) ? "# " + c.textContent : c.dataset.pfvName));

test("pfvRenderNav draws the projects, + New project, the Templates fold, then the templates; the read-only marker and Never run on Host stay on their rows", () => {
  const t = page({ profiles: lockedInfra() });
  t.box.pfvRenderNav();
  openTemplates(t);
  const items = byCls(t.els["pf-navlist"], "pfv-ni").filter((n) => !hasCls("pfv-ni-add")(n));
  assert.deepStrictEqual(items.map((n) => byCls(n, "pfv-ni-name")[0].textContent), ["aws-ops", "runbook-host", "claude", "infra-terraform"]);
  // aws-ops holds an AWS binding and a token but no lock: Host is the user's choice, so no chip. Only the lock draws one.
  assert.deepStrictEqual(items.map((n) => texts(n, "pfv-ni-boxonly")), [[], [], [], ["Never run on Host"]]);
  assert.strictEqual(byCls(t.els["pf-navlist"], "pfv-ni-tier").length, 0, "the tier chip is gone");
  // The marker: a lock glyph plus words for a screen reader, only on the config.json profile.
  assert.deepStrictEqual(items.map((n) => byCls(n, "pfv-lock").length), [0, 0, 1, 0]);
  assert.deepStrictEqual(items.map((n) => texts(n, "pfv-sr")), [[], [], ["read-only, "], []]);
  assert.strictEqual(items[2].getAttribute("title"), "Defined in config.json (read-only)");
  // "+ New project" closes the Projects and is not a profile; the Templates fold follows it, then the templates.
  assert.strictEqual(byCls(t.els["pf-navlist"], "pfv-ni-add").length, 1);
  assert.deepStrictEqual(navOrder(t), ["aws-ops", "runbook-host", "+ New project", "# Templates (2)", "claude", "infra-terraform"]);
});

// UI simplify U11: Desk under Projects, the templates folded.
const DESK_VIEW = view("desk", { desk: true, source: "builtin", default_cwd: "/home/you/culibox", locked: ["default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"] });

test("the nav lists Desk last under Projects, before + New project", () => {
  const t = page({ profiles: [DESK_VIEW].concat(PROFILES) });
  t.box.pfvRenderNav();
  assert.deepStrictEqual(navOrder(t), ["aws-ops", "runbook-host", "desk", "+ New project", "# Templates (2)"]);
});

test("Templates is a closed fold with its count: a button, its arrow before its title; a press opens it, focus stays on it", () => {
  const t = page();
  t.box.pfvRenderNav();
  assert.deepStrictEqual(navOrder(t), ["aws-ops", "runbook-host", "+ New project", "# Templates (2)"]);
  const fold = foldOf(t);
  assert.deepStrictEqual([fold.tag, fold.type, fold.getAttribute("aria-expanded")], ["button", "button", "false"]);
  assert.strictEqual(fold.children[0].getAttribute("data-icon"), "chevron-right", "the arrow first");
  fold.focus();
  fold.click();
  assert.deepStrictEqual(navOrder(t), ["aws-ops", "runbook-host", "+ New project", "# Templates (2)", "claude", "infra-terraform"]);
  assert.strictEqual(foldOf(t).getAttribute("aria-expanded"), "true");
  assert.strictEqual(foldOf(t).children[0].getAttribute("data-icon"), "chevron-down");
  assert.strictEqual(Node.focused, foldOf(t));
  // A refetch that changes the list keeps it open, and the focus where it was.
  t.box.profiles = t.box.profiles.concat([view("new-one", { default_cwd: "/home/you/n" })]);
  t.box.pfvRenderNav();
  assert.strictEqual(foldOf(t).getAttribute("aria-expanded"), "true");
  assert.strictEqual(Node.focused, foldOf(t));
  foldOf(t).click();
  assert.deepStrictEqual(navOrder(t), ["aws-ops", "new-one", "runbook-host", "+ New project", "# Templates (2)"]);
});

test("a template on screen is never hidden in the closed fold: showing one opens it, and a repaint does not reopen what the user closed", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(foldOf(t).getAttribute("aria-expanded"), "false");
  await t.box.pfvShow("infra-terraform");
  assert.strictEqual(foldOf(t).getAttribute("aria-expanded"), "true");
  assert.deepStrictEqual(byCls(t.els["pf-navlist"], "pfv-ni").filter((n) => n.getAttribute("aria-current") === "true").map((n) => n.dataset.pfvName), ["infra-terraform"]);
  foldOf(t).click();
  t.box.pfvRenderNav();
  assert.strictEqual(foldOf(t).getAttribute("aria-expanded"), "false");
  // The project on screen loses its folder, so it is a template now: its row is not lost in the closed fold. Once, not on every repaint.
  const m = page();
  await m.box.pfvShow("aws-ops");
  m.box.profiles = m.box.profiles.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { default_cwd: "" }) : p));
  m.box.pfvRenderNav();
  assert.strictEqual(foldOf(m).getAttribute("aria-expanded"), "true");
  assert.strictEqual(nav(m, "aws-ops").getAttribute("aria-current"), "true");
  foldOf(m).click();
  m.box.profiles = m.box.profiles.concat([view("another", { default_cwd: "/home/you/a" })]);
  m.box.pfvRenderNav();
  assert.strictEqual(foldOf(m).getAttribute("aria-expanded"), "false", "the user closed it");
  // Desk is a Project here: showing it opens nothing.
  const d = page({ profiles: [DESK_VIEW].concat(PROFILES) });
  d.box.docs.desk = { name: "desk", bin: "claude", default_cwd: "/home/you/culibox" };
  await d.box.pfvShow("desk");
  assert.strictEqual(foldOf(d).getAttribute("aria-expanded"), "false");
});

test("pfvRenderNav draws no Templates fold when there is no template, and the add row alone when there is no profile", () => {
  const onlyProjects = page({ profiles: PROFILES.filter((p) => p.name === "aws-ops") });
  onlyProjects.box.pfvRenderNav();
  assert.deepStrictEqual(onlyProjects.els["pf-navlist"].children.map((c) => c.textContent), ["aws-ops", "+ New project"]);
  const none = page({ profiles: [] });
  none.box.pfvRenderNav();
  assert.deepStrictEqual(none.els["pf-navlist"].children.map((c) => c.textContent), ["+ New project"]);
});

// The M2 nav row: the name, then the lock, then `Never run on Host` when the server says Host is blocked for the profile. No tier chip:
// the tier is not a fixed property of a profile. The lock and its screen-reader words are the row's own children, before the chip.
test("a nav row is name, lock, then Never run on Host when the lock is set", () => {
  const t = page({ profiles: lockedInfra() });
  t.box.pfvRenderNav();
  openTemplates(t);
  const items = byCls(t.els["pf-navlist"], "pfv-ni").filter((n) => !hasCls("pfv-ni-add")(n));
  const order = (n) => n.children.filter((c) => c instanceof Node).map((c) => (c.tag === "svg" ? c.className.split(/\s+/).pop() + "(svg)" : c.className.split(/\s+/)[0]));
  assert.deepStrictEqual(order(items[2]), ["pfv-ni-name", "pfv-lock(svg)", "pfv-sr"], "claude: read-only");
  assert.deepStrictEqual(order(items[0]), ["pfv-ni-name"], "aws-ops: bound but not locked");
  assert.deepStrictEqual(order(items[3]), ["pfv-ni-name", "pfv-ni-boxonly"], "infra-terraform: locked");
  assert.deepStrictEqual(order(items[1]), ["pfv-ni-name"], "runbook-host: a host profile with no block");
  assert.strictEqual(byCls(items[3], "pfv-ni-boxonly")[0].children.length, 0, "nothing but the words inside a chip");
  assert.strictEqual(byCls(t.els["pf-navlist"], "pfv-ni-host").length, 0);
});

// A refetch hands back new objects. The nav is rebuilt only when what it shows changed: a new host_block sentence does, a runtime flip alone does not.
test("the nav rebuilds when host_block changes, not when only runtime does", () => {
  const t = page();
  t.box.pfvRenderNav();
  openTemplates(t);
  const at = (t.els["pf-navlist"].children.findIndex((c) => c.dataset.pfvName === "infra-terraform"));
  assert.ok(at > 0);
  const kept = t.els["pf-navlist"].children[at];
  t.box.profiles = t.box.profiles.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { runtime: "host" }) : p));
  t.box.pfvRenderNav();
  assert.strictEqual(t.els["pf-navlist"].children[at], kept, "only runtime changed: the same node");
  t.box.profiles = t.box.profiles.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { host_block: "this project is set to never run on Host" }) : p));
  t.box.pfvRenderNav();
  const now = t.els["pf-navlist"].children[at];
  assert.notStrictEqual(now, kept, "host_block changed: a new node");
  assert.deepStrictEqual(texts(now, "pfv-ni-boxonly"), ["Never run on Host"]);
});

// The lock is the vendored lock at 12px (#168). Only the desktop page draws it: pfvRenderNav and pfvDrawNote run behind pfvOnPage(), and the
// phone's own list and its note have no lock, so the phone cannot change with it.
test("read-only lock is the vendored lock", () => {
  const t = page();
  t.box.pfvRenderNav();
  openTemplates(t);
  const lock = byCls(t.els["pf-navlist"], "pfv-lock")[0];
  assert.strictEqual(lock.tag, "svg");
  assert.strictEqual(lock.getAttribute("data-icon"), "lock");
  assert.deepStrictEqual(["width", "height", "viewBox", "aria-hidden"].map((k) => lock.getAttribute(k)), ["12", "12", "0 0 24 24", "true"]);
  assert.match(lock.getAttribute("class"), /\bui-icon\b.*\bpfv-lock\b/);
  assert.ok(lock.children.length >= 1);
  assert.ok(!/pfv-lock/.test(fs.readFileSync(path.join(STATIC, "app.css"), "utf8")), "the phone's stylesheet never styles it");
  for (const f of ["app.js", "mobileterm.js", "shell.js"]) assert.ok(!/pfvLockIcon/.test(fs.readFileSync(path.join(STATIC, f), "utf8")), f + " (phone code) does not draw it");
});

test("profilepage.js draws no <svg> of its own: the lock, the ⋯ and the saved tick are the vendored set's", () => {
  const src = fs.readFileSync(path.join(STATIC, "profilepage.js"), "utf8");
  assert.ok(!/pfvIcon|PFV_STROKE|PFV_SVG|createElementNS/.test(src));
  const t = page();
  t.box.pfvRenderNav();
  assert.strictEqual(t.box.pfvDotsIcon().getAttribute("data-icon"), "ellipsis");
  assert.strictEqual(t.box.pfvDotsIcon().getAttribute("width"), "14");
});

test("pfvRenderNav marks the shown profile", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const cur = byCls(t.els["pf-navlist"], "pfv-ni").filter((n) => n.getAttribute("aria-current") === "true");
  assert.deepStrictEqual(cur.map((n) => byCls(n, "pfv-ni-name")[0].textContent), ["aws-ops"]);
});

test("a nav item shows its profile", async () => {
  const t = page();
  t.box.pfvRenderNav();
  byCls(t.els["pf-navlist"], "pfv-ni").find((n) => n.dataset.pfvName === "runbook-host").click();
  await new Promise((r) => setTimeout(r, 0));
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["runbook-host"]);
});

// P4 / G3-D6 (frame M2.1, digest-design §A2): an empty Cloud and tokens block reads "Nothing yet" as its value (13/20 500 --fg, the .pfv-main every value
// is) with the explanation as the muted 12/18 line under it (.pfv-sub); it was one muted sentence. The block in edit (no frame draws it) keeps today's
// one sentence. The words are the read model's (profileview.js), which only the desktop page and its copy list read: the phone never loads them.
test("an empty Access block: its one Websites row says any public website, then + Add access; in edit, one sentence", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  const acc = blockOf(t, "access");
  assert.deepStrictEqual(texts(acc, "pfv-ak"), ["Websites"], "a kind with nothing is left out; Websites always says what the box reaches");
  assert.deepStrictEqual(texts(acc, "pfv-aval"), ["Any public website (a list starts once it holds credentials)"]);
  const body = byCls(acc, "pfv-body")[0];
  assert.deepStrictEqual(body.children.filter((n) => n instanceof Node).map((n) => n.className.split(/\s+/).slice(0, 2).join(" ")), ["pfv-arows", "pfv-link pfv-add"], "the rows, then + Add access");
  edit(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-empty"), ["No access added yet."]);
});

// F9 (Task 16 defect 2, D2: access is tier-neutral): the empty Access editor claims nothing that is false on either tier. The old
// sentence ("It cannot use AWS, GitHub or any token, or read other folders.") is the box's, and false on Host, which runs as you.
test("F9: the empty Access editor of a Host project says no access was added, and never that it cannot use or read something", async () => {
  const t = page();
  await t.box.pfvShow("runbook-host");
  assert.strictEqual(t.run("pfvState").view.runtime, "host");
  edit(t, "access");
  const words = texts(blockOf(t, "access"), "pfv-empty");
  assert.deepStrictEqual(words, ["No access added yet."]);
  assert.doesNotMatch(blockOf(t, "access").textContent, /cannot (use|read|reach)/, "no claim of a limit Host does not have");
});

test("pfvShow fetches the stored profile and draws the head and the four blocks (spec §8): no chip, no Applies tag, no Can reach", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  assert.ok(t.calls.includes("GET /api/profiles/aws-ops"));
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.strictEqual(t.run("pfvState").doc.rev, "r1");
  const root = t.els["pfv-in"];
  assert.deepStrictEqual(titles(root), ["aws-ops"]);
  assert.deepStrictEqual(texts(root, "pfv-folder"), ["~/work/payments-api"]);
  assert.deepStrictEqual(texts(root, "chip"), [], "no box/host chip (#340)");
  assert.deepStrictEqual(subs(root), [], "no agent line under the name");
  assert.deepStrictEqual(texts(root, "pfv-sheet-h"), [], "no section title over the blocks");
  assert.deepStrictEqual(labelNames(root), ["Folder", "Access", "Claude login", "More settings"]);
  assert.ok(!/Applies to|Can reach|If you start it on Host instead|This agent will be able to/.test(root.textContent));
  assert.strictEqual(byCls(root, "pfv-tabs").length, 0, "no private copy: no tabs");
  // Edit on the three open blocks; More settings is closed to its line, with Show.
  assert.deepStrictEqual(byText(root, "button", "Edit").map((b) => b.getAttribute("aria-label")), ["Edit folder", "Edit access", "Edit Claude login"]);
  assert.deepStrictEqual(byText(root, "button", "Edit").map((b) => !!b.onclick), [true, true, true]);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Show").length, 1);
  assert.ok(byText(root, "button", "+ Add access")[0].onclick, "+ Add access opens its block");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-main"), ["~/work/payments-api"]);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub"), ["New session opens on: Box · in place (automatic)"]);
  // Access: a row per kind, one line per grant, with reachModel's tags and words.
  const acc = blockOf(t, "access");
  assert.deepStrictEqual(texts(acc, "pfv-ak"), ["Cloud", "Tokens", "Websites"]);
  assert.deepStrictEqual(texts(acc, "pfv-aval"), [
    "AWS prod-read PROD · read only. Write only after you grant a window.", "AWS staging-read · read only",
    "grafana-prod production · reaches grafana.acme.example.com", "the built-in list",
  ]);
  assert.deepStrictEqual(texts(acc, "pfv-tag"), ["PROD", "production"]);
  assert.deepStrictEqual(texts(blockOf(t, "login"), "pfv-main"), ["default · your login on Host"]);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-main"), ["opus-5-5 · effort high · permissions default"]);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-more-sum"), ["Also: CLAUDE.md imports, environment and args, never run on Host"]);
});

test("the page reads the meta lists only once /api/meta has answered", async () => {
  // Before it has, no connection or token is called missing: nothing is known of either list.
  const t = page({ metaLoaded: false, awscEntries: [], stEntries: [] });
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-miss").length, 0);
  const t2 = page({ awscEntries: [], stEntries: [] });
  await t2.box.pfvShow("aws-ops");
  assert.ok(byCls(t2.els["pfv-in"], "pfv-miss").length >= 1, "once meta answered, a bound name it lacks is missing");
});

test("a missing credential row reads Not found in Credentials, in the error colour, with Remove", async () => {
  const t = page({ awscEntries: [{ name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" }] });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { aws_connections: ["prod-read", "staging-read"] });
  await t.box.pfvShow("aws-ops");
  const miss = byCls(t.els["pfv-in"], "pfv-miss");
  assert.strictEqual(miss.length, 1);
  assert.strictEqual(miss[0].textContent, "Not found in Credentials");
  const line = miss[0].parent;
  assert.match(line.textContent, /^AWS staging-read · Not found in Credentials · Remove$/);
  const rm = byText(line, "button", "Remove");
  assert.strictEqual(rm.length, 1);
  assert.strictEqual(rm[0].getAttribute("aria-label"), "Remove AWS staging-read");
  // Remove opens the block with the row taken away, pending until Save.
  rm[0].click();
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.deepStrictEqual(t.run("pfvState").edits.access.values.aws.map((e) => [e.name, e.removed === true]), [["prod-read", false], ["staging-read", true]]);
});

// pfvMonoNodes marks machine text. Its pattern once used lookbehind, which Safari before 16.4 cannot parse (no-lookbehind.test.js); it
// now says the same without it. REF is that former pattern, word for word (node has lookbehind, so it can still be the oracle), and the
// two are compared on the page's own wording and on a deterministic spread of strings built from the pieces that matter to it.
const PFV_MACHINE_REF = [
  "(?<![\\w.])~?(?:\\/[\\w.@+-]+)+\\/?",
  "(?<![\\w.@/-])(?:[a-z0-9*][a-z0-9-]*\\.)+[a-z]{2,}(?![\\w-])",
  "(?<!\\d)\\d{12}(?!\\d)",
  "\\b[a-z]{2}(?:-[a-z]+)+-\\d\\b",
  "\\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+\\b",
  "\\bbox\\/<branch>",
  "(?<=^Shares ).+?(?= from the original)",
  "(?<=^repo ).+$",
].join("|");
function monoRef(text, known) {
  const s = String(text == null ? "" : text);
  const esc = (k) => k.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const own = (Array.isArray(known) ? known : []).filter((k) => typeof k === "string" && k !== "").map(esc);
  const re = new RegExp((own.length ? "(?:" + own.join("|") + ")|" : "") + PFV_MACHINE_REF, "g");
  const out = [];
  let at = 0;
  for (const m of s.matchAll(re)) {
    if (m[0] === "") continue;
    if (m.index > at) out.push(["text", s.slice(at, m.index)]);
    out.push(["mono", m[0]]);
    at = m.index + m[0].length;
  }
  if (at < s.length) out.push(["text", s.slice(at)]);
  return out;
}

test("pfvMonoNodes marks the same machine text as the lookbehind pattern it replaced", () => {
  const t = page();
  const got = (text, known) => Array.from(t.box.pfvMonoNodes(text, known)).map((n) => (typeof n === "string" ? ["text", n] : ["mono", n.textContent]));
  const wording = [
    "Claude Code · claude-opus-5-5 · high effort", "~/work/payments-api read/write · nothing else on this machine", "/home/you/other-repo/docs",
    "account 111111111111, eu-west-1", "api.example.com", "*.example.org", "GRAFANA_SERVICE_ACCOUNT_TOKEN", "box/<branch>", "Shares README.md, docs/a.md from the original",
    "repo payments-api, runbooks", "repo web", "Not found in Credentials", "Read only: contents, pull requests. 1-hour tokens.", "see /a/b.c, then ~/d and e.f.g.com",
    "/a//b", "x/a-/b", "foo.bar/baz.qux.com", "https://a.example.com/c", "a@b.example.com", "1234567890123", "x123456789012y", "Shares  from the original", "repo ",
    "", "plain words only",
  ];
  for (const s of wording) for (const known of [undefined, [], ["claude-opus-5-5"], ["x.y", "a(b)"]]) assert.deepStrictEqual(got(s, known), monoRef(s, known), JSON.stringify(s));
  const pieces = ["/", "~", ".", "-", "@", "+", "a", "b", "z", "1", "0", " ", "_", "A", "Z", "*", "repo ", "Shares ", " from the original", "box/<branch>", "eu-west-1",
    "123456789012", "example.com", "x.y", "/home", "claude-opus-5-5", "\n"];
  let seed = 12345;
  const rnd = (n) => { seed = (seed * 1103515245 + 12345) % 2147483648; return Math.floor((seed / 2147483648) * n); };
  for (let i = 0; i < 20000; i++) {
    let s = "";
    for (let k = rnd(9); k >= 0; k--) s += pieces[rnd(pieces.length)];
    const known = rnd(4) === 0 ? ["claude-opus-5-5", "x.y"] : undefined;
    assert.deepStrictEqual(got(s, known), monoRef(s, known), JSON.stringify([s, known]));
  }
});

test("a GitHub App deleted from Credentials reads Not found in Credentials on the profile that binds it, with Remove in edit mode", async () => {
  const ghView = view("gh-ops", { default_cwd: "/home/you/work/web", github_owners: ["acme"], github_repos: [{ owner: "acme", repos: ["web"] }], github_permissions: { contents: "read" }, network: "allowlist" });
  const ghDoc = { name: "gh-ops", bin: "claude", runtime: "box", default_cwd: "/home/you/work/web", github: { owners: [{ owner: "acme", app: "acme-bot", repos: ["web"] }], permissions: { contents: "read" } }, rev: "r9" };
  const mk = (over) => page(Object.assign({ profiles: PROFILES.concat([ghView]), docs: { "gh-ops": ghDoc } }, over));

  // ghApps (the /api/meta list the page holds) no longer has acme-bot.
  const t = mk({ ghApps: ["acme-app"] });
  await t.box.pfvShow("gh-ops");
  const miss = byCls(t.els["pfv-in"], "pfv-miss");
  assert.deepStrictEqual(miss.map((n) => n.textContent), ["Not found in Credentials"]);
  const row = miss[0].parent.parent.parent;
  assert.match(row.textContent, /^GitHubacme \(web\) · /, "the GitHub row, its owner and repos");
  assert.match(miss[0].parent.textContent, /^acme \(web\) · Not found in Credentials · Remove$/);

  // Still defined: no mark. Before /api/meta has answered nothing is known, so no mark either.
  const ok = mk({ ghApps: ["acme-bot"] });
  await ok.box.pfvShow("gh-ops");
  assert.strictEqual(byCls(ok.els["pfv-in"], "pfv-miss").length, 0);
  const early = mk({ ghApps: [], metaLoaded: false });
  await early.box.pfvShow("gh-ops");
  assert.strictEqual(byCls(early.els["pfv-in"], "pfv-miss").length, 0);

  // A token owner: a deleted GitHub token reads the same.
  const tokDoc = { ...ghDoc, github: { owners: [{ owner: "acme", token: "gh-pat", repos: ["web"] }] } };
  const tk = mk({ docs: { "gh-ops": tokDoc }, ghApps: ["acme-bot"] });
  await tk.box.pfvShow("gh-ops");
  assert.deepStrictEqual(byCls(tk.els["pfv-in"], "pfv-miss").map((n) => n.textContent), ["Not found in Credentials"]);

  // Edit mode: the row keeps its place, can be removed, and says so until the owner is signed in with a login that exists.
  const ed = mk({ ghApps: ["acme-app"] });
  await ed.box.pfvShow("gh-ops");
  byText(ed.els["pfv-in"], "button", "Edit").find((b) => b.getAttribute("aria-label") === "Edit access").click();
  const inEdit = byCls(ed.els["pfv-in"], "pfv-miss");
  assert.deepStrictEqual(inEdit.map((n) => n.textContent), ["Not found in Credentials"]);
  assert.strictEqual(byText(inEdit[0].parent.parent, "button", "Remove").length, 1);
  const sel = ed.els["pfv-in"].all((n) => n.tag === "select" && n.children.some((o) => o.value === "app:acme-bot"))[0];
  assert.ok(sel, "the login select is drawn, and keeps the stored login selectable");
  assert.strictEqual(sel.value, "app:acme-bot");
  sel.value = "app:acme-app";
  sel.onchange({ target: sel });
  assert.strictEqual(byCls(ed.els["pfv-in"], "pfv-miss").length, 0, "re-pointed to an App that exists, the row stops saying it is gone");
});

test("a Host project has the same four blocks, says New session opens on Host, and offers no Switch to box", async () => {
  const t = page();
  await t.box.pfvShow("runbook-host");
  const root = t.els["pfv-in"];
  assert.deepStrictEqual(texts(root, "chip"), []);
  assert.deepStrictEqual(labelNames(root), ["Folder", "Access", "Claude login", "More settings"]);
  assert.strictEqual(byCls(root, "pfv-applies").length, 0);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-main"), ["~/runbooks"]);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub"), ["New session opens on: Host"]);
  assert.strictEqual(byText(root, "button", "Switch to box").length, 0);
  assert.strictEqual(byCls(root, "pfv-add").length, 1, "+ Add access on any tier: adding to a Host project moves it to Box in the same save");
  assert.ok(!/Everything you can|If you start it on Host instead/.test(root.textContent));
});

test("a Host project whose saved tier is unknown does not say New session opens on Host", async () => {
  const t = page();
  t.box.profiles = PROFILES.map((p) => (p.name === "runbook-host" ? Object.assign({}, p, { saved_tier_unknown: true }) : p));
  await t.box.pfvShow("runbook-host");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub"), ["New session opens on: Box · in place (automatic)"]);
});

test("a read-only profile has no Edit, the config.json note and no menu", async () => {
  const t = page();
  await t.box.pfvShow("claude");
  const root = t.els["pfv-in"];
  assert.strictEqual(byText(root, "button", "Edit").length, 0);
  assert.deepStrictEqual(texts(root, "pfv-note"), ["Defined in config.json. Duplicate it to change it."]);
  assert.strictEqual(byText(root, "button", "Start session").length, 1);
  assert.strictEqual(byCls(root, "menu").length, 0);
  assert.strictEqual(byCls(root, "btn-icon").length, 0);
  assert.strictEqual(byText(root, "button", "Switch to box").length, 0, "a profile you cannot edit has nothing to switch");
});

// The page head (UI plan 4 Task 3, design digest §B1.4 and §B2): the kit's page head, the one the other five Settings pages draw
// (settingshead.js): an H1, the one line, the actions, a 1x16 divider, then Esc ✕ (settingsEscButton). Start session is the one
// primary; the ⋯ is the kit's 28px icon button; Duplicate… on a profile you cannot change is a secondary.
const headOf = (root) => byCls(root, "pfv-head")[0];
const shownActions = (root) => byCls(headOf(root), "page-actions")[0].children.filter((c) => c instanceof Node && !c.hidden);

test("an editable profile: Start session is the primary, then ⋯, a divider and Esc ✕", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const root = t.els["pfv-in"];
  const [start, more, sep, esc, ...rest] = shownActions(root);
  assert.deepStrictEqual(rest, [], "four things in the head's actions: the note about unsaved changes is hidden while nothing changed");
  assert.strictEqual(start.tag, "button");
  assert.strictEqual(start.textContent, "Start session");
  assert.deepStrictEqual(classesOf(start), ["btn", "btn-primary"]);
  // ⋯: the kit's icon button (28px comes from .btn-icon, see settings-shell.test.js), inside the wrapper the menu hangs from.
  assert.ok(classesOf(more).includes("pfv-more"));
  const dots = byCls(more, "btn-icon")[0];
  assert.deepStrictEqual(classesOf(dots), ["btn", "btn-icon"]);
  assert.strictEqual(dots.getAttribute("aria-label"), "More actions for aws-ops");
  assert.strictEqual(dots.getAttribute("title"), "More actions");
  assert.strictEqual(dots.getAttribute("aria-haspopup"), "menu");
  assert.deepStrictEqual(byCls(more, "menu").length, 1, "the kit menu is untouched");
  assert.deepStrictEqual(classesOf(sep), ["set-sep"]);
  assert.strictEqual(sep.getAttribute("aria-hidden"), "true");
  assert.deepStrictEqual(classesOf(esc), ["btn", "btn-ghost", "btn-sm", "set-esc"], "settingsEscButton");
  assert.strictEqual(esc.getAttribute("aria-label"), "Close (Esc)");
  assert.strictEqual(esc.textContent, "Esc", "the close is the x glyph (#168), not the ✕ text");
  assert.deepStrictEqual(esc.children.filter((c) => c.tag === "svg").map((c) => [c.getAttribute("data-icon"), c.getAttribute("width")]), [["x", "12"]]);
  esc.click();
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("close:")), ["close:settings-modal"]);
  // One primary in the whole view.
  assert.strictEqual(root.all((n) => classesOf(n).includes("btn-primary")).length, 1);
});

test("a read-only profile: Start session is the primary and Duplicate… is a secondary", async () => {
  const t = page();
  await t.box.pfvShow("claude");
  const root = t.els["pfv-in"];
  const [start, dup, sep, esc, ...rest] = shownActions(root);
  assert.deepStrictEqual(rest, []);
  assert.deepStrictEqual([start.textContent, classesOf(start)], ["Start session", ["btn", "btn-primary"]]);
  assert.strictEqual(dup.textContent, "Duplicate…", "the label is exactly Duplicate…, like the menu's");
  assert.deepStrictEqual(classesOf(dup), ["btn"]);
  assert.deepStrictEqual(classesOf(sep), ["set-sep"]);
  assert.ok(classesOf(esc).includes("set-esc"));
  assert.deepStrictEqual(root.all((n) => /Duplicate/.test(n.textContent) && classesOf(n).some((c) => /primary/.test(c))), [], "no element with Duplicate in it is a primary");
  assert.strictEqual(root.all((n) => classesOf(n).some((c) => /primary/.test(c))).length, 1, "Start session is the only primary");
  dup.click();
  assert.strictEqual(t.run("pfvState").page, "dup", "it opens the Duplicate page");
});

test("the profile page's H1s carry their full text as a title: a long name ellipsizes in a narrow window (final review M6)", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const [h1] = byCls(headOf(t.els["pfv-in"]), "page-title");
  assert.strictEqual(h1.getAttribute("title"), "aws-ops", "the overview's head: the profile's name, whole");
  const n = await newPage();
  assert.strictEqual(byCls(rootOf(n), "page-title")[0].getAttribute("title"), "New project", "New project");
  const d = page();
  await d.box.pfvShow("aws-ops");
  await dupFromMenu(d);
  assert.strictEqual(byCls(rootOf(d), "page-title")[0].getAttribute("title"), "Copy of aws-ops", "Duplicate");
});

test("the head: the name is an h1 with the folder on the line under it; no chip, no agent line, no section title (spec §8)", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const root = t.els["pfv-in"];
  const [h1] = byCls(headOf(root), "page-title");
  assert.strictEqual(h1.tag, "h1");
  assert.strictEqual(h1.textContent, "aws-ops");
  const [folder] = byCls(headOf(root), "pfv-folder");
  assert.strictEqual(folder.tag, "p");
  assert.strictEqual(folder.textContent, "~/work/payments-api");
  assert.strictEqual(folder.parent, h1.parent.parent, "under the title row, in the head's text column");
  assert.strictEqual(byCls(headOf(root), "chip").length, 0);
  assert.strictEqual(byCls(headOf(root), "page-desc").length, 0, "no agent line");
  assert.deepStrictEqual(texts(root, "pfv-sheet-h"), []);
  // A template has no folder of its own: no second line.
  const n = page();
  await n.box.pfvShow("infra-terraform");
  assert.strictEqual(byCls(headOf(n.els["pfv-in"]), "pfv-folder").length, 0);
});

test("the head is correct whenever the page draws: on the first open (after the dialog is the page) and on a redraw", async () => {
  const t = page();
  // Before the dialog is the page (selectSettingsTab's first call) nothing is drawn: the head would be a phone's.
  t.els["settings-modal"].classList.remove("as-page");
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-head").length, 0);
  // openSettings calls pfvShow again once openDialog made it the page.
  t.els["settings-modal"].classList.add("as-page");
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(byCls(t.els["pfv-in"], "set-esc").length, 1);
  t.run("pfvRender()");
  assert.strictEqual(byCls(t.els["pfv-in"], "set-esc").length, 1, "a redraw replaces the head, it does not stack a second Esc ✕");
});

test("pfvHeaderPrimary: Start session is the one primary until a block is in edit, then the head has none (Save is)", async () => {
  const t = page();
  const pri = t.box.pfvHeaderPrimary;
  assert.strictEqual(pri({ readOnly: false, editing: false }), "start");
  assert.strictEqual(pri({ readOnly: true, editing: false }), "start", "a profile you cannot change still starts");
  assert.strictEqual(pri({ readOnly: false, editing: true }), "none");
  // The head follows it: with a block open, Start session is a secondary.
  await t.box.pfvShow("aws-ops");
  byText(t.els["pfv-in"], "button", "Edit")[0].click();
  const [start] = shownActions(t.els["pfv-in"]);
  assert.strictEqual(start.textContent, "Start session");
  assert.deepStrictEqual(classesOf(start), ["btn"], "demoted while a block is open");
  assert.strictEqual(byCls(headOf(t.els["pfv-in"]), "btn-primary").length, 0);
});

test("Edit is a ghost small button in column 3 with the block's aria-label; More settings has Show there, then Edit and Hide", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const labels = t.run("PFV_EDIT_LABEL");
  const blocks = byCls(t.els["pfv-in"], "pfv-block");
  assert.deepStrictEqual(blocks.map((b) => b.dataset.block), ["folder", "access", "login", "more"]);
  for (const b of blocks) {
    const id = b.dataset.block;
    // Label, body, act: the grid's three columns in this order (label 132px, value, Edit).
    assert.deepStrictEqual(b.children.map((c) => classesOf(c)[0]), ["pfv-label", "pfv-body", "pfv-act"], id);
    const btns = byCls(b.children[2], "btn");
    assert.deepStrictEqual(btns.map((n) => n.textContent), id === "more" ? ["Show"] : ["Edit"], id);
    assert.deepStrictEqual(classesOf(btns[0]).slice(0, 3), ["btn", "btn-ghost", "btn-sm"], id);
    if (id !== "more") assert.strictEqual(btns[0].getAttribute("aria-label"), labels[id], id);
    assert.strictEqual(btns[0].type, "button");
  }
  clickBtn(blockOf(t, "more"), "Show");
  const act = byCls(blockOf(t, "more"), "pfv-act")[0];
  assert.deepStrictEqual(byCls(act, "btn").map((n) => n.textContent), ["Edit", "Hide"]);
  assert.strictEqual(byText(act, "button", "Edit")[0].getAttribute("aria-label"), "Edit more settings");
});

// Frame M2.1 (design digest §B2): Advanced is the last block of the one card, a normal block with an Edit button and no collapse:
// its label with "none set" / "N set" under it, the helper as its value, Edit in column 3.

test("More settings is the last block of the one card: closed to what is in use and one muted line, Show opens what each setting is, Hide closes it", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const sheets = byCls(t.els["pfv-in"], "pfv-sheet");
  assert.strictEqual(sheets.length, 1, "one card");
  const more = blockOf(t, "more");
  assert.strictEqual(more.parent, sheets[0]);
  assert.deepStrictEqual(sheets[0].children.map((b) => b.dataset.block), ["folder", "access", "login", "more"]);
  assert.strictEqual(labelName(byCls(more, "pfv-label")[0]), "More settings");
  const sum = byCls(more, "pfv-more-sum");
  assert.deepStrictEqual(sum.map((n) => [n.tag, n.textContent]), [["p", "Also: CLAUDE.md imports, environment and args, never run on Host"]]);
  // UI simplify U11: closed, it says the values in use, not their names.
  assert.deepStrictEqual(texts(more, "pfv-main"), ["opus-5-5 · effort high · permissions default"]);
  const show = byText(more, "button", "Show")[0];
  assert.strictEqual(show.getAttribute("aria-expanded"), "false");
  assert.strictEqual(show.getAttribute("aria-controls"), byCls(more, "pfv-body")[0].id);
  show.click();
  const open = blockOf(t, "more");
  assert.strictEqual(byCls(open, "pfv-more-sum").length, 0);
  assert.strictEqual(byCls(open, "pfv-main").length, 0, "shown, the rows say it: nothing twice");
  assert.deepStrictEqual(byCls(open, "pfv-arow").map((r) => [texts(r, "pfv-ak")[0], texts(r, "pfv-aval")[0]]), [
    ["Model", "claude-opus-5-5"], ["Effort", "high"], ["Permissions", "default"], ["CLAUDE.md imports", "read-only copies"],
    ["Environment and args", "none set"], ["Never run on Host", "off"],
  ]);
  const hide = byText(open, "button", "Hide")[0];
  assert.strictEqual(hide.getAttribute("aria-expanded"), "true");
  assert.strictEqual(Node.focused, hide, "focus stays on the button");
  hide.click();
  assert.strictEqual(byCls(blockOf(t, "more"), "pfv-more-sum").length, 1);
  assert.strictEqual(Node.focused, byText(blockOf(t, "more"), "button", "Show")[0]);
  // Another project opens closed again.
  clickBtn(blockOf(t, "more"), "Show");
  await t.box.pfvShow("runbook-host");
  assert.strictEqual(byCls(blockOf(t, "more"), "pfv-more-sum").length, 1);
});

test("Never run on Host is on screen while it is on, with More settings closed and shown; off, it is only one of the names inside", async () => {
  const t = page({ profiles: lockedInfra() });
  t.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { box_only: true });
  await t.box.pfvShow("infra-terraform");
  const more = blockOf(t, "more");
  assert.deepStrictEqual(texts(more, "pfv-main"), ["model default · effort default · permissions default · Never run on Host"]);
  assert.deepStrictEqual(texts(more, "pfv-more-sum"), ["Also: CLAUDE.md imports, environment and args"], "said once");
  clickBtn(more, "Show");
  const row = byCls(blockOf(t, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Never run on Host");
  assert.deepStrictEqual(texts(row, "pfv-aval"), ["on"]);
});

test("More settings shown lists the starting environment, arguments and variables by name, never a value", async () => {
  const t = page();
  DOCS["aws-ops"].args = ["--verbose"];
  DOCS["aws-ops"].env = { LOG_LEVEL: "debug" };
  try {
    await t.box.pfvShow("aws-ops");
    clickBtn(blockOf(t, "more"), "Show");
    const rows = byCls(blockOf(t, "more"), "pfv-arow").map((r) => [texts(r, "pfv-ak")[0], texts(r, "pfv-aval")[0]]);
    assert.deepStrictEqual(rows.filter(([k]) => ["Arguments", "Environment", "Environment and args"].includes(k)), [["Arguments", "--verbose"], ["Environment", "LOG_LEVEL"]]);
    assert.ok(!/debug/.test(blockOf(t, "more").textContent), "a variable's value is never drawn");
  } finally {
    delete DOCS["aws-ops"].args;
    delete DOCS["aws-ops"].env;
  }
});

test("an editable profile has Start session and a menu with Duplicate… and a red Delete… (the kit menu: profile-menu.test.js)", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const root = t.els["pfv-in"];
  const [start] = byText(root, "button", "Start session");
  assert.ok(classesOf(start).includes("btn-primary"));
  const menu = byCls(root, "menu")[0];
  assert.ok(menu.hidden, "closed until the ⋯ button opens it");
  assert.strictEqual(menu.getAttribute("aria-label"), "aws-ops actions");
  const items = byCls(menu, "menu-item");
  assert.deepStrictEqual(items.map((i) => i.textContent), ["Duplicate…", "Delete…"]);
  assert.ok(items[1].className.includes("is-danger"));
  const more = byCls(root, "btn-icon")[0];
  assert.strictEqual(more.getAttribute("aria-label"), "More actions for aws-ops");
  assert.strictEqual(more.getAttribute("aria-expanded"), "false");
  more.click();
  assert.strictEqual(menu.hidden, false);
  assert.strictEqual(more.getAttribute("aria-expanded"), "true");
  more.click();
  assert.strictEqual(menu.hidden, true);
});

test("Start session preselects the profile", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  byText(t.els["pfv-in"], "button", "Start session")[0].click();
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("spawn:")), ["spawn:aws-ops"]);
});

// A private copy's page, drawn: the profile row carries clone_of and not_home; the document is the minimal one.
async function cloneShow(nh, over) {
  const prof = view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", auto_return: true, not_home: nh });
  const t = page(Object.assign({ profiles: [prof] }, over));
  const real = t.box.api;
  t.box.api = async (p, o) => (p === "/api/profiles/gitops-clone" ? { name: "gitops-clone", bin: "claude", runtime: "box" } : real(p, o));
  await t.box.pfvShow("gitops-clone");
  await new Promise((r) => setImmediate(r));
  return { t, came: blockOf(t, "came") };
}

// The rows of Not home, their buttons and the branches are on the Came home page: camehomepage.test.js and camehome.test.js have the
// tests that were here.
test("a private copy has a Came home row after Folder: the count, one line for work not home, and Open; no tabs and no branches", async () => {
  const nh = { base: "main", branches: [{ branch: "<i>a", reason: "not-ff" }, { branch: "b", reason: "off" }] };
  const { t, came } = await cloneShow(nh, { repos: [{ repo: "/r", profiles: ["gitops-clone"], base: "main", waiting: 47, cut: false, newest: 1, error: "" }] });
  assert.deepStrictEqual(byCls(t.els["pfv-in"], "pfv-block").map((b) => b.dataset.block), ["folder", "came", "access", "login", "more"]);
  assert.strictEqual(labelName(byCls(came, "pfv-label")[0]), "Came home");
  assert.deepStrictEqual(texts(came, "pfv-main"), ["47 branches not on main yet"]);
  const link = byCls(came, "pfv-came-nh")[0];
  assert.strictEqual(link.textContent, "2 branches not home");
  assert.ok(link.title.includes("box/<i>a") && link.title.endsWith("Open the Came home page"));
  assert.strictEqual(came.all((n) => n.tag === "i").length, 0);
  await link.click();
  clickBtn(came, "Open");
  assert.deepStrictEqual(t.box.openedHome, [["gitops-clone", "nothome"], ["gitops-clone", ""]]);
  assert.strictEqual(byText(came, "button", "Open")[0].getAttribute("aria-label"), "Open Came home");
  assert.strictEqual(t.box.countGets, 1);
  for (const c of ["pfv-tabs", "pfv-tabpanel", "pfv-kept", "pfv-nh-row"]) assert.strictEqual(byCls(t.els["pfv-in"], c).length, 0, c);
  assert.strictEqual(byText(t.els["pfv-in"], "button", "Bring work home now").length, 0);
});

test("the Came home row: nothing waiting, all home, and files not committed", async () => {
  const none = await cloneShow(undefined, { repos: [{ repo: "/r", profiles: ["gitops-clone"], base: "main", waiting: 0 }] });
  assert.deepStrictEqual([texts(none.came, "pfv-main"), byCls(none.came, "pfv-came-nh").length], [["Nothing waiting"], 0]);
  const files = await cloneShow({ base: "main", branches: [], uncommitted: 2 });
  assert.deepStrictEqual(texts(files.came, "pfv-came-nh"), ["2 files not committed"]);
});

test("a count read again changes the Came home row in place: a form open in another block keeps what was typed", async () => {
  const { t } = await cloneShow(undefined, {});
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  const line = byCls(blockOf(t, "came"), "pfv-main")[0];
  t.box.repos = [{ repo: "/r", profiles: ["gitops-clone"], base: "dev", waiting: 1 }];
  await t.run("chCountRead()");
  assert.strictEqual(line.textContent, "1 branch not on dev yet");
  assert.strictEqual(byCls(blockOf(t, "came"), "pfv-main")[0], line);
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5");
});

test("a project that is not a private copy has no Came home row, reads no count, and keeps Kept from boxes under its blocks", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  await new Promise((r) => setImmediate(r));
  assert.strictEqual(t.box.countGets, 0);
  assert.strictEqual(blockOf(t, "came"), undefined);
  assert.deepStrictEqual(t.els["pfv-in"].children.slice(-2).map((n) => n.className), ["pfv-sheet", "pfv-kept"], "what boxes keep for it stays reachable");
});

test("a profile with flagged files shows the count as a link that opens its review (#346)", async () => {
  const prof = view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", auto_return: true, flagged: 2 });
  const t = page({ profiles: [prof] });
  const opened = [];
  t.box.openHandback = (sel) => opened.push(sel);
  const real = t.box.api;
  t.box.api = async (p, o) => (p === "/api/profiles/gitops-clone" ? { name: "gitops-clone", bin: "claude", runtime: "box" } : real(p, o));
  await t.box.pfvShow("gitops-clone");
  const ws = byCls(t.els["pfv-in"], "pfv-block").find((b) => b.dataset.block === "folder");
  const link = byCls(ws, "pfv-flagged")[0];
  assert.strictEqual(link.textContent, "2 files flagged for your review");
  link.click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(opened)), [{ cloneOf: "/home/you/work/k8s-gitops" }]);
});

test("boxes unavailable on a box profile: the Folder block's reason line is red, the consequence is not", async () => {
  const t = page({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" });
  await t.box.pfvShow("aws-ops");
  const folder = blockOf(t, "folder");
  assert.deepStrictEqual(texts(folder, "pfv-main"), ["~/work/payments-api"]);
  assert.deepStrictEqual(texts(folder, "pfv-red"), ["Boxes are unavailable on this machine: Docker is not installed."]);
  const sub = byCls(folder, "pfv-sub");
  assert.strictEqual(sub.length, 3, "where New session opens, the reason, and the consequence");
  assert.strictEqual(sub[0].textContent, "New session opens on: Box · in place (automatic)");
  assert.ok(!sub[2].className.includes("pfv-red"));
  assert.strictEqual(sub[2].textContent, "Sessions of this project can't start until Docker is installed.");
});

test("boxes unavailable on a profile that names no tier: it says its sessions start on this machine, in the same two lines", async () => {
  const t = page({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" });
  t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" }; // names no tier
  await t.box.pfvShow("infra-terraform");
  const folder = blockOf(t, "folder");
  assert.deepStrictEqual(texts(folder, "pfv-main"), ["No folder: picked in New session"]);
  assert.deepStrictEqual(texts(folder, "pfv-red"), ["Boxes are unavailable on this machine: Docker is not installed."]);
  const sub = byCls(folder, "pfv-sub");
  assert.strictEqual(sub.length, 3);
  assert.strictEqual(sub[0].textContent, "New session opens on: Box · in place (automatic)");
  assert.ok(!sub[2].className.includes("pfv-red"));
  assert.strictEqual(sub[2].textContent, "Until it is, sessions start on this machine, uncontained.");
});

test("boxes unavailable, a profile that names no tier under default_runtime box: the list row's runtime_asked keeps the can't-start line", async () => {
  const t = page({
    boxRuntime: "", boxUnavailableReason: "Docker is not installed",
    profiles: PROFILES.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { runtime_asked: "box" }) : p)),
  });
  t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
  await t.box.pfvShow("infra-terraform");
  assert.strictEqual(byCls(blockOf(t, "folder"), "pfv-sub")[2].textContent, "Sessions of this project can't start until Docker is installed.");
});

test("pfvDelete confirms in red, deletes, and shows the next profile in list order", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  t.box.gone = "aws-ops";
  await t.box.pfvDelete();
  assert.ok(t.calls.includes("confirm:Delete project:danger"));
  assert.ok(t.calls.includes("DELETE /api/profiles/aws-ops?rev=r1"), "the delete names the revision the page opened");
  assert.strictEqual(t.run("pfvState").name, "infra-terraform", "the profile that followed it in the list");
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["infra-terraform"]);
});

test("deleting the last profile in the list shows the one before it", async () => {
  const t = page();
  await t.box.pfvShow("runbook-host");
  t.box.gone = "runbook-host";
  await t.box.pfvDelete();
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
});

test("a declined confirm deletes nothing, and a failed delete keeps the profile on screen with the error", async () => {
  const t = page({ confirmAnswer: false });
  await t.box.pfvShow("aws-ops");
  await t.box.pfvDelete();
  assert.ok(!t.calls.some((c) => c.startsWith("DELETE")));
  assert.strictEqual(t.run("pfvState").name, "aws-ops");

  const f = page();
  await f.box.pfvShow("aws-ops");
  f.box.apiFail = new Error("boom");
  await f.box.pfvDelete();
  assert.strictEqual(f.run("pfvState").name, "aws-ops");
  assert.deepStrictEqual(texts(f.els["pfv-in"], "pfv-err"), ["Delete failed: boom"]);
});

// The saved list (savedlist.js) on the project page, with the list the test gives as GET /api/saved's answer.
function savedPage(items, over) {
  const t = page(Object.assign({ mobileActive: () => false, innerWidth: 1440 }, over));
  const real = t.box.api;
  t.savedGets = 0;
  t.box.api = async (p, o) => {
    if (p === "/api/saved") { t.savedGets++; if (items === null) throw new Error("no answer"); return { items: typeof items === "function" ? items() : items }; }
    const got = await real(p, o);
    return o && o.method === "DELETE" && t.warning ? { warning: t.warning } : got;
  };
  for (const f of ["shellnest.js", "shelldock.js", "reviewmodel.js", "savedmodel.js", "savedlist.js"]) t.run(fs.readFileSync(path.join(STATIC, f), "utf8"));
  return t;
}
const savedItem = (id, project, more) => Object.assign({ id, kind: "prompt", name: "N" + id, project, text: "a b", rev: 1, starts: true, gone: false }, more);

test("the Saved row is on every project's page, before Claude login, read on each show and painted in place", async () => {
  let items = [savedItem("1", "aws-ops"), savedItem("2", "aws-ops", { kind: "command" }), savedItem("3", "")];
  const t = savedPage(() => items);
  await t.box.pfvShow("aws-ops");
  await new Promise((r) => setTimeout(r, 0));
  assert.deepStrictEqual(labelNames(t.els["pfv-in"]).slice(-3), ["Saved", "Claude login", "More settings"]);
  const row = blockOf(t, "saved"), btn = byText(row, "button", "Edit")[0];
  assert.deepStrictEqual([texts(row, "pfv-main"), texts(row, "pfv-sub")], [["1 prompt, 1 command"], ["N1, N2"]]);
  btn.focus();
  items = [];
  await t.box.svLoad();
  assert.strictEqual(blockOf(t, "saved"), row, "not drawn again");
  assert.deepStrictEqual([texts(row, "pfv-main"), btn.textContent], [["Nothing saved yet"], "Add"]);
  assert.strictEqual(t.doc.activeElement, btn);
  const n = t.savedGets;
  await t.box.pfvShow("claude"); // defined in config.json: its items are not in that file
  await new Promise((r) => setTimeout(r, 0));
  assert.strictEqual(t.savedGets, n + 1);
  assert.deepStrictEqual(texts(blockOf(t, "saved"), "pfv-main"), ["Nothing saved yet"]);
});

test("pfvDelete says how many saved items go with the project, and shows the server's warning when they could not be removed", async () => {
  const goes = async (items, over) => { const t = savedPage(items, Object.assign({ confirmAnswer: false }, over)); await t.box.pfvShow("aws-ops"); await t.box.pfvDelete(); return /Its [^.]*\./.exec(t.box.asked[0].body); };
  const three = ["1", "2", "3"].map((i) => savedItem(i, "aws-ops"));
  assert.strictEqual((await goes([...three, savedItem("4", "")]))[0], "Its 3 saved prompts and commands go with it.");
  assert.strictEqual(await goes([savedItem("4", "")]), null);
  assert.strictEqual((await goes(null))[0], "Its saved prompts and commands go with it.");
  assert.strictEqual(await goes(three, { profiles: PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { reverts: true }) : p)) }), null, "it goes back to config.json's");

  const t = savedPage(three);
  t.warning = "The project was deleted, but its items are still in the saved list.";
  await t.box.pfvShow("aws-ops");
  t.box.gone = "aws-ops";
  await t.box.pfvDelete();
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
  assert.deepStrictEqual(t.box.toasts, [[t.warning, "error"]]);
});

test("pfvDelete asks about the project it was pressed on: one that was left while the count was read is not asked about", async () => {
  let go;
  const t = savedPage(() => []);
  await t.box.pfvShow("aws-ops");
  t.box.svGoesWith = () => new Promise((r) => { go = r; });
  const done = t.box.pfvDelete();
  await t.box.pfvShow("runbook-host");
  go(0);
  await done;
  assert.deepStrictEqual([t.box.asked, t.calls.filter((c) => c.startsWith("DELETE"))], [[], []]);
});

test("the menu's Delete… runs pfvDelete", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  t.box.gone = "aws-ops";
  const del = byText(t.els["pfv-in"], "button", "Delete…")[0];
  await del.click();
  assert.ok(t.calls.includes("DELETE /api/profiles/aws-ops?rev=r1"));
  assert.notStrictEqual(t.run("pfvState").name, "aws-ops");
});

test("the page is a no-op on a phone's modal (no .as-page)", async () => {
  const t = page();
  t.els["settings-modal"].classList.remove("as-page");
  await t.box.pfvShow("aws-ops");
  assert.deepStrictEqual(t.calls, []);
  assert.strictEqual(t.els["pfv-in"].children.length, 0);
});

test("a slower answer for the profile you left does not replace the one on screen", async () => {
  const t = page();
  let release;
  const slow = new Promise((r) => { release = r; });
  const real = t.box.api;
  t.box.api = async (p, o) => { if (p === "/api/profiles/aws-ops") { await slow; return DOCS["aws-ops"]; } return real(p, o); };
  const first = t.box.pfvShow("aws-ops");
  await t.box.pfvShow("infra-terraform");
  release();
  await first;
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["infra-terraform"]);
});

test("machine text (paths, hosts, ids, env names) is drawn in the mono class, words are not", async () => {
  const t = page();
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod"] });
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "more"), "Show");
  const mono = texts(t.els["pfv-in"], "pfv-mono");
  for (const want of ["claude-opus-5-5", "~/work/payments-api", "grafana.acme.example.com"]) assert.ok(mono.includes(want), want + " is machine text");
  assert.ok(!mono.some((m) => /read only|Read only|New session/.test(m)));
  edit(t, "access");
  const inEdit = texts(t.els["pfv-in"], "pfv-mono");
  for (const want of ["222222222222", "eu-west-1", "GRAFANA_SERVICE_ACCOUNT_TOKEN"]) assert.ok(inEdit.includes(want), want + " is machine text in the open block");
});

test("the nav is not drawn in a phone's modal", () => {
  const t = page();
  t.els["settings-modal"].classList.remove("as-page");
  t.box.pfvRenderNav();
  assert.strictEqual(t.els["pf-navlist"].children.length, 0);
});

test("a credential that /api/meta lists later stops being missing (pfvMetaChanged redraws)", async () => {
  const t = page({ awscEntries: [{ name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" }] });
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-miss").length, 1);
  t.box.awscEntries = t.box.awscEntries.concat([{ name: "staging-read", account_id: "111111111111", region: "eu-west-1" }]);
  t.box.pfvMetaChanged();
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-miss").length, 0);
});

test("a refetched profile list redraws the page from the fresh row", async () => {
  // A profile that stores no runtime takes the resolved tier, the row's: when the list says the instance default changed, the page follows.
  // (One that stores a runtime keeps it, whatever the row says: pfvTierOf.)
  const t = page();
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"]);
  delete t.box.docs["aws-ops"].runtime;
  t.box.profiles = PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { aws_connections: undefined, tokens: undefined, network: "open" }) : p));
  await t.box.pfvShow("aws-ops");
  const opens = () => byCls(blockOf(t, "folder"), "pfv-sub")[0].textContent;
  assert.strictEqual(opens(), "New session opens on: Box · in place (automatic)");
  // The list is fetched again (app.js loadProfiles -> renderProfileList -> pfvRenderNav) and the row changed.
  t.box.profiles = t.box.profiles.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { runtime: "host" }) : p));
  t.box.pfvRenderNav();
  assert.strictEqual(opens(), "New session opens on: Host");
});

// --- delete keeps the page steady -------------------------------------------------

test("a deleted profile leaves the screen as soon as the DELETE succeeds, before the list reloads", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  let release;
  t.box.loadProfiles = () => new Promise((r) => { release = () => r(true); });
  const done = t.box.pfvDelete();
  await new Promise((r) => setTimeout(r, 0));
  await new Promise((r) => setTimeout(r, 0));
  assert.ok(t.calls.includes("DELETE /api/profiles/aws-ops?rev=r1"));
  assert.strictEqual(t.run("pfvState").name, "", "nothing selected while the reload is out");
  assert.strictEqual(titles(t.els["pfv-in"]).length, 0, "the deleted profile's header, Start session and menu are gone");
  assert.ok(!byCls(t.els["pf-navlist"], "pfv-ni-name").some((n) => n.textContent === "aws-ops"), "and its nav row");
  release();
  await done;
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
});

test("a failed list reload cannot bring the deleted profile back, even when it was the only one", async () => {
  const lone = page({ profiles: [PROFILES[1]] });
  lone.box.loadProfiles = async () => false; // the reload failed and left the list as it was
  await lone.box.pfvShow("aws-ops");
  await lone.box.pfvDelete();
  assert.strictEqual(lone.run("pfvState").name, "");
  // Nothing left to show: the New project page (R19), not a blank pane and not the profile that was deleted.
  assert.deepStrictEqual(titles(lone.els["pfv-in"]), ["New project"]);
  assert.ok(!lone.calls.some((c) => c === "GET /api/profiles/aws-ops" && lone.calls.indexOf(c) !== lone.calls.lastIndexOf(c)), "never fetched again");

  const many = page();
  many.box.loadProfiles = async () => false;
  await many.box.pfvShow("aws-ops");
  await many.box.pfvDelete();
  assert.strictEqual(many.run("pfvState").name, "infra-terraform");
  assert.ok(!byCls(many.els["pf-navlist"], "pfv-ni-name").some((n) => n.textContent === "aws-ops"));
});

test("if you moved to another profile while the DELETE was out, that profile stays", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "DELETE") { await new Promise((r) => { release = r; }); } return real(p, o); };
  const done = t.box.pfvDelete();
  await new Promise((r) => setTimeout(r, 0));
  await new Promise((r) => setTimeout(r, 0));
  await t.box.pfvShow("runbook-host");
  release();
  await done;
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
});

// --- an open block is never redrawn from under the user -----------------------------

test("showing the same profile again (tab select) while a block is open fetches nothing and redraws nothing", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  t.run('pfvState.openBlock = "more"');
  const before = t.els["pfv-in"].children.slice();
  const calls = t.calls.length;
  await t.box.pfvShow();
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(t.calls.length, calls, "no GET");
  assert.ok(t.els["pfv-in"].children.every((c, i) => c === before[i]), "the same nodes");
  // The edit tasks decide leaving: an explicit move to another profile still goes.
  await t.box.pfvShow("infra-terraform");
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
  assert.strictEqual(t.run("pfvState").openBlock, "");
});

test("an answer that lands after a block was opened does not replace the stored profile", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (p === "/api/profiles/aws-ops") { await new Promise((r) => { release = r; }); return Object.assign({}, DOCS["aws-ops"], { rev: "r9" }); } return real(p, o); };
  const slow = t.box.pfvShow("aws-ops"); // the tab was selected again
  await new Promise((r) => setTimeout(r, 0));
  t.run('pfvState.openBlock = "more"'); // and the user started editing meanwhile
  release();
  await slow;
  assert.strictEqual(t.run("pfvState").doc.rev, "r1");
});

// --- a refetch that changes nothing changes nothing on screen ----------------------

test("a list refetch with the same data keeps the nav, the page, the focus and the open menu", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const navKids = t.els["pf-navlist"].children.slice();
  const pageKids = t.els["pfv-in"].children.slice();
  byCls(t.els["pfv-in"], "btn-icon")[0].click();
  const menu = byCls(t.els["pfv-in"], "menu")[0];
  assert.strictEqual(menu.hidden, false);
  const focused = navKids[2];
  focused.focus();
  t.box.profiles = PROFILES.map((p) => Object.assign({}, p)); // loadProfiles returns new objects every time
  t.box.pfvRenderNav();
  assert.ok(t.els["pf-navlist"].children.every((c, i) => c === navKids[i]), "the nav buttons are the same nodes");
  assert.ok(t.els["pfv-in"].children.every((c, i) => c === pageKids[i]), "the page is not rebuilt");
  assert.strictEqual(menu.hidden, false, "the menu stays open");
  assert.strictEqual(Node.focused, focused, "focus stays");
});

test("an /api/credentials answer that changes nothing does not redraw; one that changes a row does", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const kids = t.els["pfv-in"].children.slice();
  t.box.pfCredsView = JSON.parse(JSON.stringify(t.box.pfCredsView));
  t.box.pfvMetaChanged();
  assert.ok(t.els["pfv-in"].children.every((c, i) => c === kids[i]), "same nodes");
  t.box.pfCredsView = { store: { initialized: true, locked: false }, aws: [{ name: "prod-read", prod: true, elevate: { max_minutes: 45 } }] };
  t.box.pfvMetaChanged();
  assert.ok(t.els["pfv-in"].children.some((c, i) => c !== kids[i]), "a changed elevate window redraws");
  assert.match(t.els["pfv-in"].textContent, /max 45 min/);
});

test("when the list itself changes the nav is rebuilt and the focused row keeps focus by name", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const old = t.els["pf-navlist"].children.slice();
  old[1].focus(); // runbook-host, the second Project
  const name = byCls(old[1], "pfv-ni-name")[0].textContent;
  t.box.profiles = PROFILES.concat([view("zzz-new", { default_cwd: "/home/you/zzz" })]);
  t.box.pfvRenderNav();
  const now = t.els["pf-navlist"].children;
  assert.strictEqual(now.length, old.length + 1);
  assert.notStrictEqual(now[1], old[1]);
  assert.ok(t.els["pf-navlist"].contains(Node.focused), "focus is on a button that is still in the nav, not on the one that was replaced");
  assert.strictEqual(byCls(Node.focused, "pfv-ni-name")[0].textContent, name);
});

test("clicking a nav row keeps its button and moves aria-current", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const items = t.els["pf-navlist"].children.slice();
  items[1].focus(); // runbook-host
  await items[1].click();
  await new Promise((r) => setTimeout(r, 0));
  assert.ok(t.els["pf-navlist"].children.every((c, i) => c === items[i]), "no rebuild");
  assert.strictEqual(Node.focused, items[1]);
  assert.deepStrictEqual(t.els["pf-navlist"].children.filter((n) => n.getAttribute("aria-current") === "true").map((n) => byCls(n, "pfv-ni-name")[0].textContent), ["runbook-host"]);
});

// --- every class the page draws has a rule ------------------------------------------

test("every pfv- class in the profile page scripts has a rule in desktop.css (classnames.test.js cannot see helper-built classes)", () => {
  const src = ["profilepage.js", "pfv-workspace.js", "pfv-cloud.js", "pfv-advanced.js", "pfv-new.js"].map((f) => fs.readFileSync(path.join(STATIC, f), "utf8")).join("\n");
  const css = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const used = new Set();
  for (const m of src.matchAll(/"([^"\n]*)"/g)) {
    for (const tok of m[1].split(/\s+/)) if (/^pfv-[a-z][a-z-]*[a-z]$/.test(tok)) used.add(tok);
  }
  assert.ok(used.size > 40, "the scan found the page's classes");
  const missing = [...used].filter((c) => !new RegExp("\\." + c + "(?![\\w-])").test(css));
  assert.deepStrictEqual(missing, []);
});

test("More settings of a private copy: the copy location and the shared files are machine text, bring work home is words", async () => {
  const prof = view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", clone_share: ["CLAUDE.md"], auto_return: true });
  const t = page({ profiles: [prof] });
  const real = t.box.api;
  t.box.api = async (p, o) => (p === "/api/profiles/gitops-clone" ? { name: "gitops-clone", bin: "claude", runtime: "box", clone_of: "/home/you/work/k8s-gitops", default_cwd: "/home/you/box-clones/k8s-gitops", clone_share: ["CLAUDE.md"] } : real(p, o));
  await t.box.pfvShow("gitops-clone");
  assert.strictEqual(texts(blockOf(t, "more"), "pfv-more-sum")[0], "Also: copy location, shared files, bring work home, CLAUDE.md imports, environment and args, never run on Host");
  clickBtn(blockOf(t, "more"), "Show");
  const rows = byCls(blockOf(t, "more"), "pfv-arow");
  const row = (k) => rows.find((r) => texts(r, "pfv-ak")[0] === k);
  assert.deepStrictEqual([texts(row("Copy location"), "pfv-aval")[0], texts(row("Copy location"), "pfv-mono")], ["~/box-clones/k8s-gitops · read and write", ["~/box-clones/k8s-gitops"]]);
  assert.deepStrictEqual([texts(row("Shared files"), "pfv-aval")[0], texts(row("Shared files"), "pfv-mono")], ["CLAUDE.md · read only", ["CLAUDE.md"]]);
  assert.deepStrictEqual(texts(row("Bring work home"), "pfv-aval"), ["automatically, as box/<branch> branches in your repo"]);
  assert.deepStrictEqual(texts(row("Bring work home"), "pfv-mono"), ["box/<branch>"]);
});

// --- editing one block at a time (spec 5.5, 5.6) ----------------------------------------

const field = (t, key) => t.els["pfv-in"].all((n) => n.dataset && n.dataset.pfvField === key)[0];
const blockOf = (t, id) => byCls(t.els["pfv-in"], "pfv-block").find((b) => b.dataset.block === id);
const clickBtn = (root, text) => byText(root, "button", text)[0].click();
// edit: a block's Edit, as the user reaches it: More settings is closed to one line with Show, so it is shown first.
const edit = (t, id) => {
  const shown = byText(blockOf(t, id), "button", "Show");
  if (id === "more" && shown.length) shown[0].click();
  return clickBtn(blockOf(t, id), "Edit");
};
const settle = () => new Promise((r) => setTimeout(r, 0));
const pickModel = (t, v) => { const m = field(t, "options.model"); m.value = v; m.onchange(); };
// aws-ops with a readable folder, so Also reachable has a Folder row to put an error under.
const withFolder = () => PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { context_paths: ["/home/you/other-repo/docs"] }) : p));
// The block's form reads the stored profile, which holds the folder too.
const withFolderDoc = (t) => { t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { context_paths: ["/home/you/other-repo/docs"] }); return t; };
const gone400 = () => apiErr(400, { error: 'profile "aws-ops": context_paths[0] "/home/you/other-repo/docs": does not exist', field: "context_paths[0]" });

test("Edit opens More settings as a form: the Agent part (command, model, effort), the private copy, Advanced and Never run on Host; the rest stays read-only", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const more = blockOf(t, "more");
  assert.ok(more.className.includes("pfv-editing"));
  assert.strictEqual(t.run("pfvState").openBlock, "more");
  assert.strictEqual(byText(more, "button", "Edit").length, 0, "the Edit link goes while the block is open");
  assert.strictEqual(field(t, "bin").value, "claude");
  assert.strictEqual(field(t, "options.model").value, "claude-opus-5-5");
  assert.strictEqual(field(t, "options.effort").dataset.value, "high");
  assert.strictEqual(field(t, "account"), undefined, "the Claude login is its own block's");
  assert.deepStrictEqual(texts(more, "pfv-msec-h"), ["Agent", "Private copy", "Advanced"]);
  assert.deepStrictEqual(byCls(more, "pfv-flabel").map((n) => n.textContent), [
    "Agent", "Model", "Effort", "How it works on the folder", "Environment it starts with", "Extra command-line arguments", "Environment variables",
  ]);
  assert.ok(texts(more, "pfv-check-t").some((s) => s.startsWith("Never run on Host")));
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-editing").length, 0);
  assert.strictEqual(byText(blockOf(t, "access"), "button", "Edit").length, 1);
  assert.strictEqual(Node.focused, field(t, "bin"), "focus moves into the form");
});

// The Model option with allow_custom (what GET /api/options sends): a select ending in Other..., and under it a text field for the id.
const CUSTOM_DEFS = OPTION_DEFS.map((d) => (d.key === "model" ? Object.assign({}, d, { allow_custom: true }) : d));
const customWrap = (t) => byCls(blockOf(t, "more"), "opt-custom")[0];
const customInput = (t) => customWrap(t).all((n) => n.tag === "input")[0];
const typeModel = (t, v) => { const i = customInput(t); i.value = v; i.oninput(); i.onchange(); };

test("More settings draws Model with allow_custom as a select ending in Other... and a hidden Model id field, until Other... is picked", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const sel = field(t, "options.model");
  assert.strictEqual(sel.tag, "select");
  assert.deepStrictEqual(Array.from(sel.children).map((o) => o.textContent), ["not set: Claude Code's default", "claude-opus-5-5", "claude-opus-5", "claude-sonnet-5", "Other..."]);
  assert.strictEqual(sel.value, "claude-opus-5-5");
  assert.strictEqual(customWrap(t).hidden, true);
  sel.value = "__other__";
  sel.onchange();
  assert.strictEqual(field(t, "options.model").value, "__other__", "a redraw keeps Other... picked while the field is empty");
  assert.strictEqual(customWrap(t).hidden, false);
  assert.strictEqual(byCls(customWrap(t), "opt-custom-hint")[0].textContent, "Type a model id, or pick one from the list.", "empty: the reason, not the hint");
  assert.strictEqual(customWrap(t).all((n) => n.tag === "label")[0].textContent, "Model id");
});

test("a typed model id is saved as typed; a stored id that is not a choice opens on Other... with the field filled", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  field(t, "options.model").value = "__other__";
  field(t, "options.model").onchange();
  typeModel(t, "claude-opus-5-6");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].options.model, "claude-opus-5-6");
  // Saved: the page now shows the stored id, and editing it opens on Other... with the field filled (it was a made-up choice before).
  edit(t, "more");
  assert.strictEqual(field(t, "options.model").value, "__other__");
  assert.strictEqual(customInput(t).value, "claude-opus-5-6");
  assert.strictEqual(customWrap(t).hidden, false);
  // Picking a listed choice again drops the typed text.
  field(t, "options.model").value = "claude-sonnet-5";
  field(t, "options.model").onchange();
  assert.strictEqual(customWrap(t).hidden, true);
  await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(t.box.puts[1].options.model, "claude-sonnet-5");
});

test("a stored model id that is not valid opens on Other... with the field filled and marked, and saves as it is", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: { model: "Claude Opus 5.6", effort: "high" } });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  assert.strictEqual(field(t, "options.model").value, "__other__");
  assert.strictEqual(customInput(t).value, "Claude Opus 5.6");
  assert.ok(customInput(t).classList.contains("is-bad"));
  typeModel(t, "claude-opus-5-6");
  assert.ok(!customInput(t).classList.contains("is-bad"));
});

// Fix round 1: Other... picked with the field empty or not an id holds Save (a field refusal under the Model, nothing is sent), the stored
// model is never replaced by that state, the reason is on the line under the field, and picking Other... puts the focus in the field.
const customLine = (t) => byCls(customWrap(t), "opt-custom-hint")[0];
const pickEffort = (t, v) => byText(field(t, "options.effort"), "button", v)[0].click();
const EMPTY_LINE = "Type a model id, or pick one from the list.";
const BAD_LINE = "That is not a valid model id: use lowercase letters, digits, dots, dashes and square brackets.";

test("Other... with an empty field holds Save and says why; the stored model is not cleared; a valid id then saves", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  field(t, "options.model").value = "__other__";
  field(t, "options.model").onchange();
  assert.strictEqual(Node.focused, customInput(t), "the field has the focus right after Other... is picked");
  assert.strictEqual(customLine(t).textContent, EMPTY_LINE);
  pickEffort(t, "low");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.strictEqual(t.box.puts.length, 0, "nothing is sent");
  assert.strictEqual(t.run("pfvState").doc.options.model, "claude-opus-5-5", "the stored model is untouched");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-ferr").length, 1, "a refusal is drawn under the Model field");
  assert.strictEqual(field(t, "options.model").value, "__other__", "and the form still shows what the user picked");
  assert.strictEqual(customLine(t).textContent, EMPTY_LINE);
  typeModel(t, "claude-opus-5-6");
  assert.strictEqual(customLine(t).textContent, "An exact version needs a Claude Code new enough to know it.");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].options.model, "claude-opus-5-6");
  assert.strictEqual(t.box.puts[0].options.effort, "low");
});

test("Other... with an invalid id holds Save too, and the draft keeps the model it had", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  field(t, "options.model").value = "__other__";
  field(t, "options.model").onchange();
  const i = customInput(t);
  i.value = "Claude Opus";
  i.oninput();
  assert.strictEqual(customLine(t).textContent, BAD_LINE);
  pickEffort(t, "low");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.strictEqual(t.box.puts.length, 0);
  assert.strictEqual(customInput(t).value, "Claude Opus", "what was typed stays in the field");
  assert.strictEqual(customLine(t).textContent, BAD_LINE);
  // Back to a listed choice: not held, and the saved model is that choice.
  field(t, "options.model").value = "claude-sonnet-5";
  field(t, "options.model").onchange();
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].options.model, "claude-sonnet-5");
});

test("(not set) picked on purpose still clears the model, and a redraw while Other... is open keeps the typed text and the hold", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  field(t, "options.model").value = "";
  field(t, "options.model").onchange();
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.ok(!t.box.puts[0].options.model, "cleared on purpose");
  const u = page({ optionDefs: CUSTOM_DEFS });
  await u.box.pfvShow("aws-ops");
  edit(u, "more");
  field(u, "options.model").value = "__other__";
  field(u, "options.model").onchange();
  customInput(u).value = "Bad Id";
  customInput(u).oninput();
  pickEffort(u, "low"); // redraws the form
  assert.strictEqual(customInput(u).value, "Bad Id");
  assert.strictEqual(field(u, "options.model").value, "__other__");
  assert.strictEqual(await clickBtn(blockOf(u, "more"), "Save"), false);
  assert.strictEqual(u.box.puts.length, 0);
});

test("after a held Save, typing a valid id takes the Fix the Model id first line away at once, not at the next blur", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  field(t, "options.model").value = "__other__";
  field(t, "options.model").onchange();
  pickEffort(t, "low");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.strictEqual(texts(blockOf(t, "more"), "pfv-ferr").length, 1);
  const i = customInput(t);
  i.value = "Bad Id";
  i.oninput();
  assert.strictEqual(texts(blockOf(t, "more"), "pfv-ferr").filter((x) => x !== "").length, 1, "still invalid: the refusal stays");
  i.value = "claude-opus-5-6";
  i.oninput();
  const shownRefusals = () => byCls(blockOf(t, "more"), "pfv-ferr").filter((n) => !n.hidden && n.textContent !== "").length;
  assert.strictEqual(shownRefusals(), 0, "valid: the refusal is gone before the field is left");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].options.model, "claude-opus-5-6");
});

test("a stored id that is not valid holds Save from the start, with the reason under the field", async () => {
  const t = page({ optionDefs: CUSTOM_DEFS });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: { model: "Claude Opus 5.6", effort: "high" } });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  assert.strictEqual(customLine(t).textContent, BAD_LINE);
  pickEffort(t, "low");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.strictEqual(t.box.puts.length, 0);
});

test("no unsaved changes until something changes; then the header says so with Show, and the footer Discard", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const head = byCls(t.els["pfv-in"], "pfv-unsaved")[0];
  assert.ok(head.hidden, "a form that was opened and not touched holds no changes");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Cancel").length, 1);
  pickModel(t, "claude-sonnet-5");
  assert.strictEqual(head.hidden, false);
  assert.strictEqual(head.textContent, "Unsaved changes" + "Show");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-dirty"), ["Unsaved changes"]);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Discard").length, 1);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Cancel").length, 0);
  pickModel(t, "claude-opus-5-5");
  assert.ok(head.hidden, "back to what was stored is no change");
});

test("save sends the merged profile with rev and schema, then shows it read-only with Saved", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  const ok = await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(ok, true);
  assert.strictEqual(t.box.puts.length, 1);
  const body = t.box.puts[0];
  assert.strictEqual(body.rev, "r1");
  assert.strictEqual(body.schema, "sch-1");
  assert.strictEqual(body.options.model, "claude-sonnet-5");
  assert.strictEqual(body.options.effort, "high", "the other agent option is carried as stored");
  assert.strictEqual(body.default_cwd, "/home/you/work/payments-api", "keys of other blocks are untouched");
  assert.deepStrictEqual(t.calls.filter((c) => c === "GET /api/profiles/aws-ops").length, 2, "one GET to show it, one after the save");
  assert.ok(t.calls.includes("loadProfiles"));
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(t.run("pfvState").doc.options.model, "claude-sonnet-5", "the page shows what is stored now");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-saved"), ["Saved"]);
  t.run("pfvExpireSaved()");
  assert.ok(byCls(blockOf(t, "more"), "pfv-saved").every((n) => n.hidden), "Saved goes after a moment");
});

test("second block save uses the rev from the refetch", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(t.box.puts[0].rev, "r1");
  edit(t, "access");
  const open = field(t, "egress_open");
  open.checked = true;
  open.onchange();
  await clickBtn(blockOf(t, "access"), "Save");
  assert.strictEqual(t.box.puts.length, 2);
  assert.strictEqual(t.box.puts[1].rev, "r20", "the revision the server gave after the first save, not the one the page opened at");
  assert.strictEqual(t.box.puts[1].egress_open, true);
  assert.strictEqual(t.box.puts[1].options.model, "claude-sonnet-5", "and it carries the first save");
});

test("a 409 shows changed-elsewhere inside the block and keeps nothing pending after Reload", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  const agent = blockOf(t, "more");
  assert.deepStrictEqual(texts(agent, "pfv-top-err"), ["This project changed elsewhere Reload"]);
  assert.strictEqual(byText(agent, "button", "Reload").length, 1);
  assert.strictEqual(t.run("pfvState").pending, true, "the change is still there until Reload");
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5");
  // The profile as it is now: somebody changed the model.
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { rev: "r7", options: { model: "claude-opus-5", effort: "high" } });
  await clickBtn(agent, "Reload");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(t.run("pfvState").doc.rev, "r7");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  assert.strictEqual(t.run("pfvState").doc.options.model, "claude-opus-5");
  assert.strictEqual(t.box.puts.length, 1, "Reload writes nothing");
});

test("Reload drops the open block's changes on purpose, whatever its click hands it, and the page has the list's new row", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed" });
  await clickBtn(blockOf(t, "more"), "Save");
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { rev: "r7" });
  t.box.loadProfiles = async () => { t.box.profiles = PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { note: "fresh" }) : p)); return true; };
  await byText(blockOf(t, "more"), "button", "Reload")[0].onclick({ type: "click" });
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(t.run("pfvState").doc.rev, "r7");
  assert.strictEqual(t.run("pfvState").view.note, "fresh");
});

test("a 409 for a profile deleted meanwhile says so, offers no Reload, and moves to the next profile", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed", gone: true });
  await clickBtn(blockOf(t, "more"), "Save");
  const agent = blockOf(t, "more");
  assert.match(texts(agent, "pfv-top-err")[0], /^This project was deleted elsewhere/);
  assert.strictEqual(byText(agent, "button", "Reload").length, 0);
  t.box.gone = "aws-ops"; // the list no longer has it
  await clickBtn(agent, "Show another project");
  assert.strictEqual(t.run("pfvState").name, "infra-terraform", "the profile that followed it, like Delete");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.ok(!byCls(t.els["pf-navlist"], "pfv-ni-name").some((n) => n.textContent === "aws-ops"));
});

test("a Reload that finds the profile gone says so too", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed" });
  await clickBtn(blockOf(t, "more"), "Save");
  t.box.getFail = apiErr(404, { error: "no such profile" });
  await clickBtn(blockOf(t, "more"), "Reload");
  assert.match(texts(blockOf(t, "more"), "pfv-top-err")[0], /^This project was deleted elsewhere/);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Reload").length, 0);
});

test("a 400 with field context_paths[0] while editing agent opens reachable too and keeps the agent change", async () => {
  const t = withFolderDoc(page({ profiles: withFolder() }));
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = gone400();
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["more", "access"], "the one-open-block rule yields to repair");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5", "the agent change is kept");
  const reach = blockOf(t, "access");
  assert.ok(reach.className.includes("pfv-editing"));
  // The error sits under the folder row, in words, not the server's sentence with its keys.
  const row = byCls(reach, "pfv-row")[0];
  assert.deepStrictEqual(texts(row, "pfv-ferr"), ["This folder no longer exists. Remove it or pick another."]);
  assert.ok(!/context_paths/.test(t.els["pfv-in"].textContent));
  // The Agent block says what is wrong and where, with a way there (approved state err2).
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), ["Not saved: a folder in Access needs a fix first. Show"]);
  // Both footers: the repair one is clean (Cancel) and says what Save also saves; the agent one is dirty (Discard).
  assert.deepStrictEqual(texts(reach, "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  assert.ok(texts(reach, "pfv-fnote").includes("Saving also saves your More settings change."));
  assert.strictEqual(byText(reach, "button", "Cancel").length, 1);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Discard").length, 1);
  // Saving from the repair block saves the same merged profile, agent change included.
  t.box.putFail = null;
  assert.strictEqual(await clickBtn(reach, "Save"), true);
  assert.strictEqual(t.box.puts.length, 2);
  assert.strictEqual(t.box.puts[1].options.model, "claude-sonnet-5");
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(Object.keys(t.run("pfvState").edits).length, 0);
});

test("cancelling the repair block keeps the other block's change; its note about the repair goes", async () => {
  const t = withFolderDoc(page({ profiles: withFolder() }));
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = gone400();
  await clickBtn(blockOf(t, "more"), "Save");
  clickBtn(blockOf(t, "access"), "Cancel");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["more"]);
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), [], "the block it pointed at is closed");
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5");
});

test("a 400 naming a field in the open block puts the words under that input and keeps the value", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": options.model: "claude-sonnet-5" is not one of the allowed values', field: "options.model" });
  await clickBtn(blockOf(t, "more"), "Save");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["more"]);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-ferr"), ['options.model: "claude-sonnet-5" is not one of the allowed values']);
  assert.ok(field(t, "options.model").className.includes("pfv-bad"));
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  // Changing that field clears its error.
  pickModel(t, "claude-opus-5");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-ferr"), []);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-invalid"), []);
});

test("an error no block owns shows at the top of the open block, and a network failure says it could not save", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": something the server invented' });
  await clickBtn(blockOf(t, "more"), "Save");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), ["something the server invented"]);
  t.box.putFail = new TypeError("Failed to fetch");
  await clickBtn(blockOf(t, "more"), "Save");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), ["Could not save this project."]);
  assert.strictEqual(t.run("pfvState").pending, true, "nothing was lost");
});

test("save sends runtime explicitly", async () => {
  const t = page();
  t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" }; // names no tier
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  await clickBtn(blockOf(t, "folder"), "Save");
  assert.strictEqual(t.box.puts[0].runtime, "box", "the tier the form showed, not a blank that hands it back to the instance default");
  // With no box layer a blank tier stays blank (runtimeToSend): the server refuses an explicit box there.
  const n = page({ boxRuntime: "" });
  n.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
  await n.box.pfvShow("infra-terraform");
  edit(n, "folder");
  await clickBtn(blockOf(n, "folder"), "Save");
  assert.ok(!("runtime" in n.box.puts[0]));
});

test("discard restores the read view with no PUT", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  clickBtn(blockOf(t, "more"), "Discard");
  assert.strictEqual(t.box.puts.length, 0);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  edit(t, "more");
  assert.strictEqual(field(t, "options.model").value, "claude-opus-5-5", "the form opens on what is stored, not the discarded pick");
});

test("Edit on another block while one has changes is refused in place; a block with no changes just yields", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  edit(t, "access"); // nothing changed in Agent yet
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.ok(!blockOf(t, "more").className.includes("pfv-editing"), "the unchanged Agent form closed in favour of the new one");
  clickBtn(blockOf(t, "access"), "Cancel");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  edit(t, "access");
  assert.strictEqual(t.run("pfvState").openBlock, "more", "refused");
  assert.ok(!blockOf(t, "access").className.includes("pfv-editing"));
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-nudge"), ["Save or discard these changes first"]);
  assert.ok(blockOf(t, "more").className.includes("pfv-nudge"));
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5", "and nothing is lost");
  // The next edit takes the nudge away.
  pickModel(t, "claude-opus-5");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-nudge"), []);
});

test("a failed GET that lands after a block was opened does not redraw over it", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  let fail;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (p === "/api/profiles/aws-ops" && !(o && o.method)) { await new Promise((r) => { fail = r; }); throw new Error("offline"); } return real(p, o); };
  const slow = t.box.pfvShow("aws-ops"); // the tab was selected again
  await settle();
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  const form = field(t, "options.model");
  fail();
  await slow;
  assert.strictEqual(field(t, "options.model"), form, "the same control, not a redraw");
  assert.strictEqual(form.value, "claude-sonnet-5");
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-err"), []);
});

test("an /api/credentials answer that differs only in a field the page does not read does not redraw", async () => {
  const t = page();
  t.box.pfCredsView = { store: { initialized: true, locked: false }, aws: [{ name: "prod-read", prod: true, checked_at: "2026-11-06T10:00:00Z" }] };
  await t.box.pfvShow("aws-ops");
  const kids = t.els["pfv-in"].children.slice();
  t.box.pfCredsView = { store: { initialized: true, locked: false }, aws: [{ name: "prod-read", prod: true, checked_at: "2026-11-06T10:00:20Z" }] };
  t.box.pfvMetaChanged();
  assert.ok(t.els["pfv-in"].children.every((c, i) => c === kids[i]), "checked_at moves every few seconds and says nothing the page draws");
  t.box.pfCredsView = { store: { initialized: true, locked: false }, aws: [{ name: "prod-read", prod: true, elevate: { max_minutes: 45 } }] };
  t.box.pfvMetaChanged();
  assert.match(t.els["pfv-in"].textContent, /max 45 min/);
});

test("Manage goes to Agent accounts through the leave guard", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "login");
  // Nothing changed: no question.
  await clickBtn(blockOf(t, "login"), "Manage");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("openSettings") || c.startsWith("confirm")), ["openSettings:accounts"]);
  // Changed: the question, with its own words on both buttons. Keep editing stays.
  t.calls.length = 0;
  let asked = null;
  t.box.askConfirm = async (o) => { asked = o; return false; };
  const acct = field(t, "account");
  acct.value = "work";
  acct.onchange();
  await clickBtn(blockOf(t, "login"), "Manage");
  assert.strictEqual(asked.confirmLabel, "Discard");
  assert.strictEqual(asked.cancelLabel, "Keep editing");
  assert.ok(!t.calls.includes("openSettings:accounts"));
  assert.strictEqual(t.run("pfvState").pending, true);
  // Discard: the changes go and the page is left.
  t.box.askConfirm = async () => true;
  await clickBtn(blockOf(t, "login"), "Manage");
  assert.ok(t.calls.includes("openSettings:accounts"));
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(t.run("pfvState").openBlock, "");
});

test("pfvLeaveGuard asks only when something changed and Discard drops it", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true, "nothing open");
  edit(t, "more");
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true, "open but unchanged");
  assert.ok(!t.calls.some((c) => c.startsWith("confirm")));
  pickModel(t, "claude-sonnet-5");
  t.box.confirmAnswer = false;
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), false);
  assert.strictEqual(t.run("pfvState").pending, true);
  t.box.confirmAnswer = true;
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true);
  assert.strictEqual(t.run("pfvState").pending, false);
});

// --- Folder: the folder and where New session opens (spec §8) --------------------------------------------------------------------

// The `work` project of the spec (mock-D4): a private copy of ~/code/work holding an AWS connection, a token and two websites.
const WORK_VIEW = () => view("work", {
  default_cwd: "/home/you/box-clones/work", clone_of: "/home/you/code/work", auto_return: true, network: "allowlist",
  aws_connections: ["staging-read"], tokens: ["grafana-prod"], egress_allow: ["storage.googleapis.com", "registry.example-corp.io"],
  host_guardrail: ["AWS connection staging-read", "token grafana-prod"],
});
const WORK_DOC = {
  name: "work", bin: "claude", runtime: "box", default_cwd: "/home/you/box-clones/work", clone_of: "/home/you/code/work",
  aws_connections: ["staging-read"], tokens: ["grafana-prod"], egress_allow: ["storage.googleapis.com", "registry.example-corp.io"], rev: "w1",
};
const workPage = (over) => {
  const t = page(Object.assign({ profiles: PROFILES.concat([WORK_VIEW()]) }, over));
  t.box.docs.work = WORK_DOC;
  return t;
};
const segBtn = (t, value) => field(t, "runtime").children.find((b) => b.dataset.segvalue === value);
const HOST_LOCK_WORK = "Box, because this project has websites and a private copy. Host is one click away in New session.";

test("Folder edit: the folder field and New session opens on, Box or Host; for work Host is off with its reason, said and as its title", async () => {
  const t = workPage();
  await t.box.pfvShow("work");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Box · clone (automatic)");
  edit(t, "folder");
  const folder = blockOf(t, "folder");
  assert.deepStrictEqual(texts(folder, "pfv-flabel"), ["Folder to copy", "New session opens on"]);
  assert.strictEqual(field(t, "folder").value, "/home/you/code/work", "a private copy's folder is the folder it copies");
  assert.deepStrictEqual(field(t, "runtime").children.map((b) => b.textContent), ["Box", "Host"]);
  assert.strictEqual(field(t, "runtime").dataset.value, "box");
  assert.strictEqual(segBtn(t, "host").disabled, true);
  assert.strictEqual(segBtn(t, "host").getAttribute("title"), HOST_LOCK_WORK);
  assert.ok(texts(folder, "pfv-hint").includes(HOST_LOCK_WORK), "the reason is on screen, not only on hover");
  assert.ok(!/Applies to|Can reach|If you start it on Host instead/.test(folder.textContent));
  // Saving it as it is sends Box.
  assert.strictEqual(await clickBtn(folder, "Save"), true);
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.strictEqual(t.box.puts[0].clone_of, "/home/you/code/work");
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/box-clones/work", "the copy's own folder is untouched");
});

test("Folder edit: a plain project with nothing that needs a box offers Host; Host asks first and saves runtime host, Box saves box", async () => {
  const t = page();
  t.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { default_cwd: "/home/you/work/infra" });
  t.box.profiles = PROFILES.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { default_cwd: "/home/you/work/infra" }) : p));
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-flabel"), ["Folder", "New session opens on"]);
  assert.strictEqual(segBtn(t, "host").disabled, false);
  assert.ok(texts(blockOf(t, "folder"), "pfv-hint").includes("Automatic: a private copy for a git repo, else in place."));
  segBtn(t, "host").click();
  assert.ok(texts(blockOf(t, "folder"), "pfv-hint").includes("Runs as you, with your files, your network and your credentials."));
  assert.strictEqual(byText(blockOf(t, "folder"), "button", "Save as host…").length, 1, "a way out of the container: Save says so");
  t.box.confirmAnswer = false;
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save as host…"), false);
  assert.strictEqual(t.box.puts.length, 0, "Cancel saves nothing");
  t.box.confirmAnswer = true;
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save as host…"), true);
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/work/infra");
  // And back: Box saves box, with no question.
  edit(t, "folder");
  segBtn(t, "box").click();
  t.box.asked.length = 0;
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), true);
  assert.strictEqual(t.box.puts[1].runtime, "box");
  assert.strictEqual(t.box.asked.length, 0);
});

test("Folder edit: a picked folder saves as default_cwd for a plain project and as clone_of for a private copy", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "folder");
  lastPicker(t).pick("/home/you/work/other");
  await clickBtn(blockOf(t, "folder"), "Save");
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/work/other");
  assert.ok(!("clone_of" in t.box.puts[0]));
  const w = workPage();
  await w.box.pfvShow("work");
  edit(w, "folder");
  lastPicker(w).pick("/home/you/code/work2");
  await clickBtn(blockOf(w, "folder"), "Save");
  assert.strictEqual(w.box.puts[0].clone_of, "/home/you/code/work2");
  assert.strictEqual(w.box.puts[0].default_cwd, "/home/you/box-clones/work");
});

test("Folder edit: Host is off for every reason the rule keeps a project on Box", async () => {
  const reasons = [
    [{ context_paths: ["/home/you/docs"] }, "folders it can read"],
    [{ egress_open: true }, "websites"],
    [{ box_only: true, host_block: "this project is set to never run on Host" }, "box-only options"],
  ];
  for (const [over, word] of reasons) {
    const t = page({ profiles: PROFILES.map((p) => (p.name === "runbook-host" ? Object.assign({}, p, over) : p)) });
    await t.box.pfvShow("runbook-host");
    edit(t, "folder");
    assert.strictEqual(segBtn(t, "host").disabled, true, word);
    assert.strictEqual(segBtn(t, "host").getAttribute("title"), "Box, because this project has " + word + ". Host is one click away in New session.", word);
    assert.strictEqual(field(t, "runtime").dataset.value, "box", word + ": the seg shows what New session opens on");
    assert.strictEqual(t.run("pfvState").pending, false, word + ": opening it changes nothing");
  }
});

test("Folder edit: credentials do not lock Host: a Host project keeps its choice, and a Box project whose only box item is its credentials may pick it", async () => {
  const h = hostInfra({}, { tokens: ["grafana-prod"] });
  await h.box.pfvShow("infra-terraform");
  assert.strictEqual(texts(blockOf(h, "folder"), "pfv-sub")[0], "New session opens on: Host");
  edit(h, "folder");
  assert.strictEqual(segBtn(h, "host").disabled, false);
  assert.strictEqual(field(h, "runtime").dataset.value, "host");
  // cloudView's row: AWS connections, a GitHub binding and tokens, and nothing else a box is needed for.
  const t = cloudPage({}, { context_paths: undefined, egress_allow: undefined });
  t.box.profiles = t.box.profiles.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { context_paths: [], egress_allow: [], host_guardrail: ["AWS connections", "GitHub", "tokens"] }) : p));
  await t.box.pfvShow("aws-ops");
  edit(t, "folder");
  assert.strictEqual(segBtn(t, "host").disabled, false);
  assert.strictEqual(field(t, "runtime").dataset.value, "box");
  assert.ok(!texts(blockOf(t, "folder"), "pfv-hint").some((x) => /^Box, because/.test(x)));
});

test("the Folder block asks the folder check once per project and folder, with the project's name, and says '· git repo' (spec §8)", async () => {
  const t = workPage();
  const asked = [];
  t.box.wsCheck = (p) => { asked.push(p); return { git_repo: "/home/you/code/work", git_worktree: false, git_inside: false }; };
  await t.box.pfvShow("work");
  await settle();
  assert.deepStrictEqual(t.box.wsCheckGets, ["/api/workspace/check?path=%2Fhome%2Fyou%2Fcode%2Fwork&profile=work"], "the folder it copies, asked as New session asks it");
  const folder = blockOf(t, "folder");
  assert.deepStrictEqual(texts(folder, "pfv-main"), ["~/code/work · git repo"]);
  assert.deepStrictEqual(texts(folder, "pfv-sub"), ["New session opens on: Box · clone (automatic)"]);
  t.box.pfvRender();
  await t.box.pfvShow("work");
  await settle();
  assert.strictEqual(t.box.wsCheckGets.length, 1, "asked once, then read from what it said");
  // A plain project on a git folder: New session would make the copy, and the line says so.
  const p = page();
  p.box.wsCheck = () => ({ git_repo: "/home/you/work/payments-api" });
  await p.box.pfvShow("aws-ops");
  await settle();
  assert.deepStrictEqual(texts(blockOf(p, "folder"), "pfv-main"), ["~/work/payments-api · git repo"]);
  assert.deepStrictEqual(texts(blockOf(p, "folder"), "pfv-sub"), ["New session opens on: Box · clone (automatic)"]);
  // Not git, or no answer: no "· git repo", and in place.
  const n = page();
  await n.box.pfvShow("aws-ops");
  await settle();
  assert.deepStrictEqual(texts(blockOf(n, "folder"), "pfv-main"), ["~/work/payments-api"]);
  assert.deepStrictEqual(texts(blockOf(n, "folder"), "pfv-sub"), ["New session opens on: Box · in place (automatic)"]);
});

test("where private copies are off (cloneUnavailable), a git folder has no card New session can start, as tierModel says; no git is in place", async () => {
  const t = page({ cloneUnavailable: "clone mode is off" });
  t.box.wsCheck = () => ({ git_repo: "/home/you/work/payments-api" });
  await t.box.pfvShow("aws-ops");
  await settle();
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub"), ["New session opens on: no card (a git repo boxes as a private copy, which is not available here)"]);
  const n = page({ cloneUnavailable: "clone mode is off" });
  await n.box.pfvShow("aws-ops");
  await settle();
  assert.deepStrictEqual(texts(blockOf(n, "folder"), "pfv-sub"), ["New session opens on: Box · in place (automatic)"]);
});

test("Show keeps focus when the copy location's box VM answer lands: no redraw for nothing to say, focus kept on Hide for a warning", async () => {
  for (const reply of [{ free_bytes: 1, enough: true }, { vm: { ok: false, state: "read_only", folder: "/home/you/box-clones" } }]) {
    const t = clonePage({ estimateReply: reply });
    await t.box.pfvShow("gitops-clone");
    clickBtn(blockOf(t, "more"), "Show");
    const drawn = byCls(t.els["pfv-in"], "pfv-head")[0];
    await settle();
    const hide = byText(blockOf(t, "more"), "button", "Hide")[0];
    assert.strictEqual(Node.focused, hide, JSON.stringify(reply));
    if (!reply.vm) assert.strictEqual(byCls(t.els["pfv-in"], "pfv-head")[0], drawn, "nothing to say: no second draw");
    else {
      assert.notStrictEqual(byCls(t.els["pfv-in"], "pfv-head")[0], drawn, "the warning is drawn");
      assert.ok(byCls(blockOf(t, "more"), "pfv-asub").some((n) => /read-only box VM folder/.test(n.textContent)));
    }
  }
});

test("the copy location says when the box VM cannot give a box that folder (#383): shown in More settings and under the field in edit", async () => {
  const vm = { ok: false, state: "not_shared", folder: "/srv/clones" };
  const t = clonePage({ estimateReply: { free_bytes: 1, enough: true, vm } });
  t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { default_cwd: "/srv/clones/k8s-gitops" });
  t.box.profiles = t.box.profiles.map((p) => (p.name === "gitops-clone" ? Object.assign({}, p, { default_cwd: "/srv/clones/k8s-gitops" }) : p));
  await t.box.pfvShow("gitops-clone");
  clickBtn(blockOf(t, "more"), "Show");
  await settle();
  assert.deepStrictEqual(t.box.estimates, [{ of: "/home/you/work/k8s-gitops", dir: "/srv/clones/k8s-gitops", free_only: true, git_bytes: 0, tree_bytes: 0 }], "a free-space ask: the repo is not walked");
  const line = t.run("cdVMLine")(vm);
  const row = byCls(blockOf(t, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Copy location");
  assert.ok(texts(row, "pfv-asub").includes(line), texts(row, "pfv-asub").join("|"));
  edit(t, "more");
  await settle();
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-vmline").filter(Boolean), [line], "the copy dialog's words, under the field");
  assert.strictEqual(t.box.estimates.length, 1, "asked once for that location");
  // The VM can use it: nothing is said.
  const ok = clonePage({ estimateReply: { vm: { ok: true, folder: "/home/you/box-clones" } } });
  await ok.box.pfvShow("gitops-clone");
  clickBtn(blockOf(ok, "more"), "Show");
  await settle();
  const okRow = byCls(blockOf(ok, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Copy location");
  assert.deepStrictEqual(texts(okRow, "pfv-asub"), []);
});

// #424: the box VM line is said by vmNotSharedText and carries "Share this folder…" (a Mac only), from "settings", in More settings'
// Copy location row and under the field in edit. The link sits after the sentence, never inside it.
test("the copy location's box VM line has a Share this folder… link in More settings and under the field in edit; none off a Mac", async () => {
  const vm = { ok: false, state: "not_shared", folder: "/srv/<clones>" };
  const mk = async (on) => {
    const t = clonePage({ estimateReply: { free_bytes: 1, enough: true, vm } });
    if (on) t.box.vmFoldersOn = true;
    t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { default_cwd: "/srv/<clones>/k8s-gitops" });
    t.box.profiles = t.box.profiles.map((p) => (p.name === "gitops-clone" ? Object.assign({}, p, { default_cwd: "/srv/<clones>/k8s-gitops" }) : p));
    t.box.openVMFoldersAdd = (...a) => t.calls.push(["add", ...a]); // the script declared the real one over the stub
    await t.box.pfvShow("gitops-clone");
    clickBtn(blockOf(t, "more"), "Show");
    await settle();
    return t;
  };
  const t = await mk(true);
  const row = byCls(blockOf(t, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Copy location");
  const line = t.run("cdVMLine")(vm);
  assert.ok(line.startsWith(t.run("vmNotSharedText")("/srv/<clones>", "not_shared")), "the one source's words");
  assert.ok(texts(row, "pfv-asub").includes(line), "the sentence alone in its span");
  const btns = byText(row, "button", "Share this folder…");
  assert.strictEqual(btns.length, 1);
  btns[0].click();
  await settle();
  assert.deepStrictEqual(t.calls.filter((c) => Array.isArray(c)), [["add", "/srv/<clones>", "rw", "settings"]]);
  assert.ok(t.calls.includes("openSettings:vmfolders"), "Settings is opened by the opener itself, whatever state #vmfolders was left in");
  // under the field in edit
  t.calls.length = 0;
  edit(t, "more");
  await settle();
  const under = byText(blockOf(t, "more"), "button", "Share this folder…");
  assert.strictEqual(under.length, 1, "one link under the field, redrawn not stacked");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-vmline").filter(Boolean), [line]);
  under[0].click();
  await settle();
  assert.deepStrictEqual(t.calls.filter((c) => Array.isArray(c)), [["add", "/srv/<clones>", "rw", "settings"]]);
  // off a Mac: the sentence stays, no link
  const off = await mk(false);
  const offRow = byCls(blockOf(off, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Copy location");
  assert.ok(texts(offRow, "pfv-asub").includes(line));
  assert.strictEqual(byText(blockOf(off, "more"), "button", "Share this folder…").length, 0);
});

// #424 host review: a copy location inside a read-only VM folder gets its sentence ("Pick a location outside it") and no button, in
// More settings and under the field in edit: the button would open an add card that switches the user's read-only share to read & write.
test("the copy location's box VM line for a read-only folder has no Share this folder… button, in More settings or in edit", async () => {
  const vm = { ok: false, state: "read_only", folder: "/srv/clones" };
  const t = clonePage({ estimateReply: { free_bytes: 1, enough: true, vm } });
  t.box.vmFoldersOn = true;
  t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { default_cwd: "/srv/clones/k8s-gitops" });
  t.box.profiles = t.box.profiles.map((p) => (p.name === "gitops-clone" ? Object.assign({}, p, { default_cwd: "/srv/clones/k8s-gitops" }) : p));
  t.box.openVMFoldersAdd = (...a) => t.calls.push(["add", ...a]);
  await t.box.pfvShow("gitops-clone");
  clickBtn(blockOf(t, "more"), "Show");
  await settle();
  const line = t.run("cdVMLine")(vm);
  const row = byCls(blockOf(t, "more"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Copy location");
  assert.ok(texts(row, "pfv-asub").includes(line), "the sentence stays");
  assert.strictEqual(byText(row, "button", "Share this folder…").length, 0, "no button in More settings");
  edit(t, "more");
  await settle();
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-vmline").filter(Boolean), [line], "the sentence under the field");
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Share this folder…").length, 0, "no button under the field");
});

test("Desk (#397): its folder is fixed (read-only in Folder, no private-copy part in More), its credentials too (Access draws folders and websites only)", async () => {
  const deskView = view("desk", { desk: true, source: "builtin", default_cwd: "/home/you/culibox", locked: ["default_cwd", "clone_of", "aws", "aws_connections", "github", "tokens", "secrets"] });
  const t = page({ profiles: PROFILES.concat([deskView]) });
  t.box.docs.desk = { name: "desk", bin: "claude", runtime: "box", default_cwd: "/home/you/culibox", rev: "d1" };
  await t.box.pfvShow("desk");
  assert.deepStrictEqual(byText(t.els["pfv-in"], "button", "Edit").map((b) => b.getAttribute("aria-label")), ["Edit folder", "Edit access", "Edit Claude login"]);
  edit(t, "folder");
  assert.strictEqual(field(t, "folder"), undefined, "no folder field: it is fixed");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-main"), ["~/culibox"]);
  assert.strictEqual(segBtn(t, "host").disabled, false, "the tier is the user's");
  clickBtn(blockOf(t, "folder"), "Cancel");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.deepStrictEqual(groupsOf(t).map((g) => texts(g, "menu-label")[0]), ["Folders and websites"], "nothing to bind");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "aws", name: "staging-read" }), false);
  optBtn(t, "access", "Website").click();
  typeInto(field(t, "domain:0"), "api.example.com");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.com"]);
  for (const k of ["aws_connections", "tokens", "github"]) assert.ok(!(k in t.box.puts[0]), k + " is not written");
  edit(t, "more");
  assert.ok(!texts(blockOf(t, "more"), "pfv-msec-h").includes("Private copy"));
  assert.strictEqual(field(t, "mode-copy"), undefined);
});

// UI simplify U11: what one click on Desk starts is a row of Desk's page; it was above every project.
const DESK_DOC = { name: "desk", bin: "claude", runtime: "box", default_cwd: "/home/you/culibox", rev: "d1" };
const DESK_STATE = { path: "/home/you/culibox", state: "ours", reason: "", profile: "desk", one_click_profile: "desk" };
// deskPage: the page with Desk's own profile, and /api/desk answered with `state` (null: not read yet).
function deskPage(state) {
  const t = page({ profiles: [DESK_VIEW].concat(PROFILES) });
  t.box.docs.desk = DESK_DOC;
  t.box.drawerDesktop = () => true;
  const real = t.box.api;
  t.desk = { now: state, puts: [], fail: null };
  t.box.api = async (p, o) => {
    if (!p.startsWith("/api/desk")) return real(p, o);
    if (t.desk.fail) throw t.desk.fail;
    if (o && o.method === "PUT") {
      const b = JSON.parse(o.body);
      t.desk.puts.push([p, b]);
      t.desk.now = Object.assign({}, t.desk.now, { one_click_profile: b.profile || "desk" });
    }
    return t.desk.now;
  };
  t.run("dkReady = true");
  t.run("dkDesk = " + JSON.stringify(state));
  t.box.dkPaint = () => t.box.dkPaintSettings(); // the buttons of the sidebar are not on this page
  return t;
}
const deskSel = (t) => t.els["pfv-in"].all((n) => n.tag === "select" && n.getAttribute("aria-label") === "What the Desk button starts")[0];

test("Desk's page has the Desk button row after Folder, with today's choices; no other project's page has the setting", async () => {
  const t = deskPage(DESK_STATE);
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(deskSel(t), undefined);
  assert.ok(!t.els["pfv-in"].textContent.includes("One-click"), "nothing above another project");
  await t.box.pfvShow("desk");
  assert.deepStrictEqual(labelNames(t.els["pfv-in"]), ["Folder", "Desk button", "Access", "Claude login", "More settings"]);
  const row = blockOf(t, "deskbtn");
  assert.deepStrictEqual(deskSel(t).children.map((o) => o.textContent), ["desk (Desk)", "claude", "aws-ops", "infra-terraform", "runbook-host"]);
  assert.strictEqual(deskSel(t).value, "desk");
  assert.deepStrictEqual(texts(row, "pfv-sub"), ["What one click on the Desk button starts: Desk, unless you pick another project."]);
  assert.strictEqual(byText(row, "button", "Edit").length, 0, "the select is the control");
  assert.strictEqual(byCls(row, "desk-oneclick-gap")[0].hidden, true);
});

test("the Desk button row saves on a pick, keeps the keyboard on the select, and says a deleted project", async () => {
  const t = deskPage(Object.assign({}, DESK_STATE, { one_click_profile: "gone" }));
  await t.box.pfvShow("desk");
  const gap = () => byCls(blockOf(t, "deskbtn"), "desk-oneclick-gap")[0];
  assert.deepStrictEqual([gap().hidden, gap().textContent], [false, "One-click start gone no longer exists; choose another"]);
  const sel = deskSel(t);
  sel.focus();
  sel.value = "aws-ops";
  for (const f of sel.handlers.change) f();
  await settle();
  assert.deepStrictEqual(t.desk.puts, [["/api/desk/one-click", { profile: "aws-ops" }]]);
  assert.notStrictEqual(deskSel(t), sel, "the row is drawn again from the answer");
  assert.strictEqual(deskSel(t).value, "aws-ops");
  assert.strictEqual(Node.focused, deskSel(t));
  assert.strictEqual(gap().hidden, true);
  assert.deepStrictEqual(t.box.toasts, [["The Desk button now starts aws-ops.", ""]]);
});

test("a Desk that could not be read says so in its row, with Try again; one still being read says that", async () => {
  const t = deskPage(null);
  await t.box.pfvShow("desk");
  assert.match(blockOf(t, "deskbtn").textContent, /Reading…/);
  t.desk.fail = Object.assign(new Error("bad gateway"), { status: 502 });
  await t.box.dkRefresh();
  assert.match(blockOf(t, "deskbtn").textContent, /Could not read what it starts\./);
  assert.strictEqual(deskSel(t), undefined, "no choice that may be wrong");
  const again = () => byText(blockOf(t, "deskbtn"), "button", "Try again")[0];
  // Pressed: it reads. Failed again: the keyboard is on the new Try again.
  const first = again();
  first.focus();
  first.click();
  assert.match(blockOf(t, "deskbtn").textContent, /Reading…/);
  assert.strictEqual(again(), undefined, "one read at a time");
  await settle();
  assert.notStrictEqual(again(), first);
  assert.strictEqual(Node.focused, again());
  // Read: the keyboard is on the choice.
  t.desk.fail = null;
  t.desk.now = DESK_STATE;
  again().click();
  await settle();
  assert.strictEqual(deskSel(t).value, "desk");
  assert.strictEqual(Node.focused, deskSel(t));
});

test("Try again takes the keyboard only when it had it", async () => {
  const t = deskPage(null);
  await t.box.pfvShow("desk");
  t.desk.fail = Object.assign(new Error("bad gateway"), { status: 502 });
  await t.box.dkRefresh();
  t.desk.fail = null;
  t.desk.now = DESK_STATE;
  const other = nav(t, "aws-ops");
  other.focus();
  byText(blockOf(t, "deskbtn"), "button", "Try again")[0].click();
  await settle();
  assert.ok(deskSel(t));
  assert.strictEqual(Node.focused, other);
});

test("Never run on Host is More settings' checkbox: a set lock is ticked and clearable, ticking it saves box_only", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  edit(t, "more");
  const lab = field(t, "box_only").parent;
  assert.strictEqual(byCls(lab, "pfv-check-t")[0].own, "Never run on Host");
  assert.deepStrictEqual(texts(lab, "pfv-check-d"), ["New session offers only Box for this project."]);
  assert.ok(!/Box only/.test(blockOf(t, "more").textContent), "the old word is gone");
  tick(t, "box_only", true);
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].box_only, true);
  const l = page({ profiles: lockedInfra() });
  l.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { box_only: true });
  await l.box.pfvShow("infra-terraform");
  edit(l, "more");
  assert.strictEqual(field(l, "box_only").checked, true);
  assert.strictEqual(field(l, "box_only").disabled, false);
  tick(l, "box_only", false);
  await clickBtn(blockOf(l, "more"), "Save");
  assert.ok(!("box_only" in l.box.puts[0]), "cleared: the key goes");
});

test("Host with Never run on Host on is refused before the PUT, and the server's refusal of box_only lands in More settings", async () => {
  const t = page({ profiles: lockedInfra() });
  t.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { box_only: true });
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  assert.strictEqual(segBtn(t, "host").disabled, true);
  // A stale page could still hold Host: the pre-check stops it before any question or PUT.
  t.run("pfvState").edits.folder.values.tier = "host";
  t.run("pfvPaint()");
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save as host…"), false);
  assert.strictEqual(t.box.puts.length, 0);
  assert.strictEqual(t.box.asked.length, 0, "no host-switch confirm was opened");
  // R10: the control is "Never run on Host", so the words name it (and where it is), not the old "Box only".
  const PFV_BOX_ONLY_HOST = "Never run on Host is on, so this project cannot run on Host. Turn it off under More settings first.";
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-top-err"), [PFV_BOX_ONLY_HOST]);
  assert.strictEqual(t.run("PFV_BOX_ONLY_HOST"), PFV_BOX_ONLY_HOST);
  assert.strictEqual(t.run("PFE_BOX_ONLY_HOST"), PFV_BOX_ONLY_HOST, "profileedit.js repeats the sentence for the server's refusal");
  // The server's refusal names box_only: More settings opens with the words under the checkbox.
  const s = page();
  await s.box.pfvShow("infra-terraform");
  edit(s, "folder");
  segBtn(s, "host").click();
  s.box.putFail = apiErr(400, { error: 'profile "infra-terraform": box_only: cannot be combined with runtime: host', field: "box_only" });
  await clickBtn(blockOf(s, "folder"), "Save as host…");
  const more = blockOf(s, "more");
  assert.ok(more.className.includes("pfv-editing"));
  assert.strictEqual(field(s, "box_only").getAttribute("aria-invalid"), "true");
  assert.deepStrictEqual(texts(more, "pfv-ferr"), [PFV_BOX_ONLY_HOST], "under the checkbox it names");
  assert.deepStrictEqual(texts(blockOf(s, "folder"), "pfv-top-err"), ["Not saved: a setting in More settings needs a fix first. Show"]);
});

test("Folder to Host saves through the same pipeline; a refusal from a race shows in words in the block it names (R21)", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  segBtn(t, "host").click();
  // The websites another page added since this one loaded: credentials are no such refusal any more, a Host project holds them.
  t.box.putFail = apiErr(400, { error: 'profile "infra-terraform": egress_allow requires runtime: box', field: "egress_allow" });
  await clickBtn(blockOf(t, "folder"), "Save as host…");
  assert.strictEqual(t.box.puts[0].runtime, "host");
  const acc = blockOf(t, "access");
  assert.ok(acc.className.includes("pfv-editing"), "the block the server named opens");
  assert.ok(texts(acc, "pfv-top-err").concat(texts(acc, "pfv-ferr")).some((x) => /needs New session to open on Box\. Set New session opens on to Box, or remove it\.$/.test(x)), acc.textContent);
  assert.ok(!/egress_allow|requires runtime|Set Folder to Box/.test(t.els["pfv-in"].textContent));
});

test("the box line shows on a box project's Access, not on its Folder, Claude login or plain More settings, nor on a Host project's Access", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  for (const id of ["folder", "login", "more"]) {
    edit(t, id);
    assert.deepStrictEqual(texts(blockOf(t, id), "pfv-fnote"), [], id);
    clickBtn(blockOf(t, id), "Cancel");
  }
  edit(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-fnote"), ["Saving gives the next session a new box. Running sessions keep theirs."]);
  // #95: the network setting also reaches running sessions, and the line says so.
  tick(t, "egress_open", true);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-fnote"), ["Running sessions follow this setting from their next connection. Saving gives the next session a new box."]);
  const h = page();
  await h.box.pfvShow("runbook-host");
  edit(h, "access");
  assert.deepStrictEqual(texts(blockOf(h, "access"), "pfv-fnote"), []);
});

test("Network edit is one switch with its consequence; it saves egress_open", async () => {
  const t = page();
  // The list refetch after a save reports the posture of what was saved, as the daemon does.
  t.box.loadProfiles = async () => {
    t.box.profiles = t.box.profiles.map((p) => (p.name === "aws-ops" && t.box.docs["aws-ops"] ? Object.assign({}, p, { network: t.box.docs["aws-ops"].egress_open ? "open" : "allowlist" }) : p));
    return true;
  };
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const net = blockOf(t, "access");
  assert.deepStrictEqual(texts(net, "pfv-flabel"), []);
  assert.match(net.textContent, /Allow any public website/);
  assert.doesNotMatch(net.textContent, /allowlist|internet hosts/, "F12: Websites words");
  assert.match(net.textContent, /Private, tailnet and host addresses stay blocked either way\./);
  assert.strictEqual(byCls(net, "pfv-consq").length, 0, "no consequence until it is on");
  const sw = field(t, "egress_open");
  assert.strictEqual(sw.checked, false);
  sw.checked = true;
  sw.onchange();
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-consq"), ["The agent could then send this project's credentials to any website. Every host it contacts is logged in Activity."]);
  await clickBtn(blockOf(t, "access"), "Save");
  assert.strictEqual(t.box.puts[0].egress_open, true);
  assert.ok(texts(blockOf(t, "access"), "pfv-aval").includes("any public website"), "the Websites row says the list is lifted");
  // Turning it off removes the key.
  edit(t, "access");
  const off = field(t, "egress_open");
  assert.strictEqual(off.checked, true);
  off.checked = false;
  off.onchange();
  await clickBtn(blockOf(t, "access"), "Save");
  assert.ok(!("egress_open" in t.box.puts[1]));
});

test("changing the agent to another command drops the options it does not take, and hides their fields", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const bin = field(t, "bin");
  bin.value = "bash";
  bin.onchange();
  assert.strictEqual(field(t, "options.model"), undefined);
  assert.strictEqual(field(t, "options.effort"), undefined);
  assert.strictEqual(field(t, "account"), undefined, "a login is Claude's");
  await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(t.box.puts[0].bin, "bash");
  assert.ok(!("options" in t.box.puts[0]), "the server refuses a Claude-only option on bash");
});

test("an agent command that is neither claude nor bash opens as Other command, with its text kept", async () => {
  const t = page();
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { bin: "/opt/agents/claude" });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  assert.strictEqual(field(t, "bin").value, "__other__");
  assert.strictEqual(field(t, "bin-text").value, "/opt/agents/claude");
  assert.ok(field(t, "options.model"), "its basename is claude: the Claude options still apply");
  assert.strictEqual(t.run("pfvState").pending, false);
  const txt = field(t, "bin-text");
  txt.value = "";
  txt.oninput();
  await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(t.box.puts.length, 0, "an empty command is not sent");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-ferr"), ["A command is required."]);
});

test("the login choice: default and the saved accounts; the default is stored as no account", async () => {
  const t = page();
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { account: "work" });
  await t.box.pfvShow("aws-ops");
  edit(t, "login");
  const acct = field(t, "account");
  assert.deepStrictEqual(acct.children.map((o) => o.value), ["", "work"]);
  assert.strictEqual(acct.value, "work");
  acct.value = "";
  acct.onchange();
  await clickBtn(blockOf(t, "login"), "Save");
  assert.ok(!("account" in t.box.puts[0]));
});

test("a save that succeeds but returns warnings shows them in words", async () => {
  const t = page();
  t.box.putReply = { warnings: ["egress_allow and egress_open apply only to a profile with a credential binding; without one the box already reaches any public host"] };
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const sw = field(t, "egress_open");
  sw.checked = true;
  sw.onchange();
  await clickBtn(blockOf(t, "access"), "Save");
  const w = texts(t.els["pfv-in"], "pfv-warn");
  assert.strictEqual(w.length, 1);
  assert.ok(!/egress_/.test(w[0]));
  assert.match(w[0], /^Website settings apply only to a project that holds cloud access or a token; without one the box already reaches any public website\.$/);
});

test("a save whose reload fails still says it saved, and the next save carries the revision the save answered with", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.getFail = apiErr(500, { error: "boom" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-err"), ["Saved, but reloading it failed: boom"]);
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(t.run("pfvState").pending, false);
  // The page holds the new revision, not the one it opened: a second save is not refused for the first.
  assert.strictEqual(t.run("pfvState").doc.rev, t.box.docs["aws-ops"].rev);
  t.box.getFail = null;
  edit(t, "more");
  pickModel(t, "claude-opus-5");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts.length, 2);
  assert.notStrictEqual(t.box.puts[1].rev, "r1", "the second save names the first save's revision");
});

test("a save for a profile you have left does not draw over the one on screen", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "PUT") await new Promise((r) => { release = r; }); return real(p, o); };
  const saving = clickBtn(blockOf(t, "more"), "Save");
  await settle();
  await t.box.pfvShow("runbook-host");
  release();
  await saving;
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["runbook-host"]);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-saved").length, 0);
});

test("a read-only profile has no Edit to open, and pfvOpenBlock refuses it", async () => {
  const t = page();
  await t.box.pfvShow("claude");
  assert.strictEqual(t.box.pfvOpenBlock("more"), false);
  assert.strictEqual(t.run("pfvState").openBlock, "");
});

test("Show scrolls to the open block that has changes", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  let scrolled = null;
  blockOf(t, "more").scrollIntoView = (o) => { scrolled = o; };
  clickBtn(byCls(t.els["pfv-in"], "pfv-unsaved")[0], "Show");
  assert.strictEqual(JSON.stringify(scrolled), '{"block":"nearest"}');
});

test("picking an effort keeps focus on the lit button after the form redraws", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const xhigh = byText(field(t, "options.effort"), "button", "xhigh")[0];
  xhigh.focus();
  xhigh.click();
  assert.strictEqual(field(t, "options.effort").dataset.value, "xhigh");
  assert.strictEqual(Node.focused.textContent, "xhigh");
  assert.ok(blockOf(t, "more").contains(Node.focused), "a button of the new form, not of the one that was replaced");
  assert.strictEqual(t.run("pfvState").pending, true);
});

// --- Task 7 review minors: a stale answer after a save, and a stuck Save ---------------------------------------

test("an answer to a pfvShow that was already out before the edit cannot bring back the profile as it was before the save", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const old = JSON.parse(JSON.stringify(DOCS["aws-ops"]));
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => {
    if (p === "/api/profiles/aws-ops" && !(o && o.method) && !release) { await new Promise((r) => { release = r; }); return old; }
    return real(p, o);
  };
  const slow = t.box.pfvShow("aws-ops"); // the tab was selected again: a GET is out
  await settle();
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  const saved = t.run("pfvState").doc;
  assert.notStrictEqual(saved.rev, "r1", "the page holds the revision the save made");
  release();
  await slow;
  assert.strictEqual(t.run("pfvState").doc, saved, "the late answer is dropped");
  assert.strictEqual(t.run("pfvState").doc.options.model, "claude-sonnet-5");
});

test("a profile opened while a save is in flight still lands when the save returns first", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  let releasePut, releaseGet;
  const real = t.box.api;
  t.box.api = async (p, o) => {
    if (o && o.method === "PUT") await new Promise((r) => { releasePut = r; });
    if (p === "/api/profiles/runbook-host" && !(o && o.method)) await new Promise((r) => { releaseGet = r; });
    return real(p, o);
  };
  const saving = clickBtn(blockOf(t, "more"), "Save");
  await settle();
  const showing = t.box.pfvShow("runbook-host"); // the user clicked another profile; its GET is out
  await settle();
  releasePut(); // the save finishes before that GET lands
  await saving;
  releaseGet();
  await showing;
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.strictEqual(t.run("pfvState").doc && t.run("pfvState").doc.name, "runbook-host", "the pane is not left blank");
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["runbook-host"]);
});

test("an answer to an older pfvShow cannot replace what Reload fetched", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const old = JSON.parse(JSON.stringify(DOCS["aws-ops"]));
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => {
    if (p === "/api/profiles/aws-ops" && !(o && o.method) && !release) { await new Promise((r) => { release = r; }); return old; }
    return real(p, o);
  };
  const slow = t.box.pfvShow("aws-ops");
  await settle();
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(409, { error: "changed", code: "profile_changed" });
  await clickBtn(blockOf(t, "more"), "Save");
  t.box.putFail = null;
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { rev: "r9" });
  await clickBtn(blockOf(t, "more"), "Reload");
  assert.strictEqual(t.run("pfvState").doc.rev, "r9");
  release();
  await slow;
  assert.strictEqual(t.run("pfvState").doc.rev, "r9", "the late answer is dropped");
});

test("a throw while a save runs its course cannot leave Save and Edit refused for good", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.loadProfiles = async () => { throw new Error("boom"); };
  await assert.rejects(() => clickBtn(blockOf(t, "more"), "Save"), /boom/);
  assert.strictEqual(t.run("pfvState").saving, false);
  t.box.loadProfiles = async () => true;
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true, "Save works again");
  assert.strictEqual(t.box.puts.length, 2);
});

// --- the Workspace block (spec 5.5; pfv-workspace.js) -----------------------------------------------------------------

const CLONE_DOC = { name: "gitops-clone", bin: "claude", runtime: "box", default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", clone_share: ["CLAUDE.md", "docs/a.md"], clone_no_auto_return: true, rev: "r5" };
const cloneView = () => view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", auto_return: false });
const clonePage = (over) => {
  const t = page(Object.assign({ profiles: [cloneView(), PROFILES[1], PROFILES[3]] }, over));
  t.box.docs["gitops-clone"] = CLONE_DOC;
  return t;
};
const lastPicker = (t) => t.box.pickers[t.box.pickers.length - 1];
// openWs: the Folder block in edit, and its folder picker. openCopy: More settings in edit (its private-copy part).
async function openWs(t, name) {
  await t.box.pfvShow(name || "aws-ops");
  edit(t, "folder");
  return lastPicker(t);
}
async function openCopy(t, name) {
  await t.box.pfvShow(name || "aws-ops");
  edit(t, "more");
}
// What a click on a radio does: focus moves to it, it becomes checked, and its change handler runs.
function pickMode(t, which) {
  const r = field(t, "mode-" + which);
  r.focus();
  r.checked = true;
  r.onchange();
}
const typeInto = (n, text) => { n.value = text; n.oninput(); };
const ferrs = (t) => texts(blockOf(t, t.run("pfvState").openBlock || "folder"), "pfv-ferr");

test("Folder edit: the folder picker and New session opens on; the ways of working on the folder are More settings'", async () => {
  const t = page();
  const pk = await openWs(t);
  const ws = blockOf(t, "folder");
  assert.ok(ws.className.includes("pfv-editing"));
  assert.strictEqual(t.run("pfvState").openBlock, "folder");
  assert.deepStrictEqual(byCls(ws, "pfv-flabel").map((n) => n.textContent), ["Folder", "New session opens on"]);
  const input = field(t, "folder");
  assert.strictEqual(input.value, "/home/you/work/payments-api");
  assert.strictEqual(t.box.pickers.length, 1, "one picker for the block");
  assert.strictEqual(pk.opts.input, input);
  assert.strictEqual(pk.opts.keepEsc, true, "Esc closes the list, not the page");
  assert.strictEqual(pk.opts.reanchor, true, "the page scrolls under the fixed list");
  assert.strictEqual(pk.opts.list.className, "pfv-wslist");
  assert.strictEqual(pk.value(), "/home/you/work/payments-api");
  assert.deepStrictEqual(texts(ws, "pfv-hint"), ["A box cannot use your whole home or system folders.", "Automatic: a private copy for a git repo, else in place."]);
  assert.strictEqual(byCls(ws, "pfv-card").length, 0, "no Work in this folder / private copy cards here");
  assert.strictEqual(field(t, "copy-dir"), undefined);
  assert.strictEqual(byText(ws, "button", "Edit").length, 0);
  assert.deepStrictEqual(texts(ws, "pfv-fnote"), []);
  assert.strictEqual(Node.focused, input, "focus goes to the folder");
  assert.strictEqual(pk.opened, 0, "but opening the block does not open the dropdown");
  input.focus();
  assert.strictEqual(pk.opened, 1, "tabbing in later does");
});

test("Folder: picking a folder is a change; Save writes default_cwd and keeps the rest of the profile", async () => {
  const t = page();
  const pk = await openWs(t);
  const head = byCls(t.els["pfv-in"], "pfv-unsaved")[0];
  assert.ok(head.hidden);
  pk.pick("/home/you/work/billing");
  assert.strictEqual(head.hidden, false);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-st-dirty"), ["Unsaved changes"]);
  assert.strictEqual(t.box.pickers.length, 1, "a pick does not draw the form again: the picker and its list stay");
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), true);
  assert.strictEqual(t.box.puts.length, 1);
  const body = t.box.puts[0];
  assert.strictEqual(body.default_cwd, "/home/you/work/billing");
  assert.strictEqual(body.clone_of, undefined);
  assert.strictEqual(body.runtime, "box");
  assert.deepStrictEqual(body.options, { model: "claude-opus-5-5", effort: "high" }, "the other blocks' values are kept");
  assert.strictEqual(body.rev, "r1");
  assert.strictEqual(t.run("pfvState").openBlock, "");
  assert.strictEqual(pk.destroyed, true, "the picker goes with the form");
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-saved"), ["Saved"]);
});

test("More settings: Work on a private copy shows the copy fields, the copy kept under ~/box-clones; Save sends clone_of and where the copy lives", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  const ws = blockOf(t, "more");
  const labels = byCls(ws, "pfv-flabel").map((n) => n.textContent);
  assert.deepStrictEqual(labels.slice(labels.indexOf("How it works on the folder"), labels.indexOf("How it works on the folder") + 3), ["How it works on the folder", "Where the copy is kept", "Files to share from your repo, read-only"]);
  assert.strictEqual(field(t, "copy-dir").value, "/home/you/box-clones/payments-api");
  assert.strictEqual(field(t, "share").value, "");
  assert.strictEqual(field(t, "auto-return").checked, true);
  assert.ok(["Bring work home automatically", "Merge into the checked-out branch"].every((w) => texts(ws, "pfv-check-t").includes(w)));
  assert.strictEqual(field(t, "merge-home").checked, false, "off unless the profile opted in");
  assert.strictEqual(field(t, "merge-home").disabled, false);
  assert.ok(texts(ws, "pfv-hint").includes("CuliBox creates it on the first session."));
  assert.ok(texts(ws, "pfv-hint").includes("Relative to the folder, one per line, at most 8."));
  assert.deepStrictEqual(texts(ws, "pfv-fnote"), ["Saving gives the next session a new box. Running sessions keep theirs."]);
  assert.strictEqual(t.box.pickers.length, 0, "the folder is the Folder block's: no picker here");
  assert.strictEqual(Node.focused, field(t, "mode-copy"), "focus stays on the radio");
  typeInto(field(t, "share"), "CLAUDE.md\ndocs/guide.md");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  const body = t.box.puts[0];
  assert.strictEqual(body.clone_of, "/home/you/work/payments-api");
  assert.strictEqual(body.default_cwd, "/home/you/box-clones/payments-api");
  assert.deepStrictEqual(body.clone_share, ["CLAUDE.md", "docs/guide.md"]);
  assert.strictEqual(body.clone_no_auto_return, undefined, "unset means on");
});

test("More settings: the copy's folder is never one another profile keeps its copy in, and what the user writes stays", async () => {
  const t = page({ profiles: PROFILES.concat([view("other", { default_cwd: "/home/you/box-clones/payments-api" })]) });
  await openCopy(t);
  pickMode(t, "copy");
  assert.strictEqual(field(t, "copy-dir").value, "/home/you/box-clones/payments-api-2", "the other profile's copy is taken");
  typeInto(field(t, "copy-dir"), "/home/you/clones/mine");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/clones/mine");
  assert.strictEqual(t.box.puts[0].clone_of, "/home/you/work/payments-api");
});

test("More settings: a private copy and back is no change, and the copy fields return as they were left", async () => {
  const t = page();
  await openCopy(t);
  const head = byCls(t.els["pfv-in"], "pfv-unsaved")[0];
  pickMode(t, "copy");
  assert.strictEqual(head.hidden, false);
  typeInto(field(t, "share"), "CLAUDE.md");
  pickMode(t, "folder");
  assert.ok(head.hidden, "back to what was stored is no change");
  assert.strictEqual(field(t, "copy-dir"), undefined);
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Cancel").length, 1);
  pickMode(t, "copy");
  assert.strictEqual(field(t, "share").value, "CLAUDE.md");
  assert.strictEqual(field(t, "copy-dir").value, "/home/you/box-clones/payments-api");
  assert.strictEqual(head.hidden, false);
});

test("More settings: a stored copy where copies cannot be chosen can pick the folder and then the copy again, with no change left", async () => {
  const stuck = async (t, name) => {
    await openCopy(t, name);
    const head = byCls(t.els["pfv-in"], "pfv-unsaved")[0];
    assert.strictEqual(field(t, "mode-copy").checked, true);
    assert.notStrictEqual(field(t, "mode-copy").disabled, true);
    pickMode(t, "folder");
    assert.strictEqual(head.hidden, false);
    assert.strictEqual(field(t, "mode-folder").checked, true);
    assert.notStrictEqual(field(t, "mode-copy").disabled, true, "the way back stays open after the redraw");
    // The copy card's own description is its one .pfv-card-d line; a reason, whatever its words, would be a second.
    const copyCard = byCls(blockOf(t, "more"), "pfv-card").filter((n) => n.textContent.includes("Work on a private copy"))[0];
    assert.strictEqual(byCls(copyCard, "pfv-card-d").length, 1, "no reason is said for a card that can be picked");
    pickMode(t, "copy");
    assert.strictEqual(field(t, "mode-copy").checked, true);
    assert.ok(head.hidden, "a copy and back is no change");
    // Saving after the way back sends the stored copy as it was: the same folder, copy, share list and auto-return opt-out.
    const stored = t.box.docs[name];
    assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
    assert.strictEqual(t.box.puts.length, 1);
    const body = t.box.puts[0];
    for (const k of ["default_cwd", "clone_of", "clone_share", "clone_no_auto_return"]) assert.deepStrictEqual(body[k], stored[k], k + " is as stored");
    assert.ok(stored.clone_of && stored.clone_share.length > 0, "the stored copy has something to lose");
  };
  await stuck(clonePage({ cloneUnavailable: "Docker is not installed" }), "gitops-clone");
  const h = page({ profiles: [view("gitops-host", { runtime: "host", default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops" }), PROFILES[1], PROFILES[3]] });
  h.box.docs["gitops-host"] = Object.assign({}, CLONE_DOC, { name: "gitops-host", runtime: "host" });
  await stuck(h, "gitops-host");
});

test("More settings: a private copy with no folder or no place for the copy, or a relative one, is refused before any PUT, and the words go when the field changes", async () => {
  const n = page();
  await openCopy(n, "infra-terraform");
  pickMode(n, "copy");
  assert.strictEqual(await clickBtn(blockOf(n, "more"), "Save"), false);
  assert.deepStrictEqual(texts(blockOf(n, "more"), "pfv-top-err"), ["Private copy: pick the folder to copy."], "the folder is the Folder block's");
  assert.strictEqual(n.box.puts.length, 0);
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  typeInto(field(t, "copy-dir"), "");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.deepStrictEqual(ferrs(t), ["Private copy: choose where the copy lives."]);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  typeInto(field(t, "copy-dir"), "~/box-clones/x");
  assert.deepStrictEqual(ferrs(t), [], "typing clears it in place");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.deepStrictEqual(ferrs(t), ["Use a full path that starts with /"]);
  assert.strictEqual(t.box.puts.length, 0);
});

test("Folder: text left in the folder field that was never picked or resolved is refused, not saved as the old folder", async () => {
  const t = page();
  const pk = await openWs(t);
  pk.type("culi"); // a search query, not a folder
  assert.strictEqual(pk.value(), "/home/you/work/payments-api");
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), false);
  assert.strictEqual(t.box.puts.length, 0);
  assert.deepStrictEqual(ferrs(t), ["Use a full path that starts with /"]);
  assert.strictEqual(field(t, "folder").value, "culi", "what the user typed is still there to fix");
  lastPicker(t).pick("/home/you/work/billing");
  assert.deepStrictEqual(ferrs(t), []);
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), true);
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/work/billing");
});

test("a refusal that names the folder, the copy's folder or a shared file goes under that control, in the block that holds it", async () => {
  const t = page();
  await openWs(t);
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": default working dir cannot be contained: it is your home', field: "default_cwd" });
  lastPicker(t).pick("/home/you");
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), false);
  assert.deepStrictEqual(ferrs(t), ["default working dir cannot be contained: it is your home"]);
  assert.ok(field(t, "folder").className.includes("pfv-bad"));
  assert.strictEqual(field(t, "folder").value, "/home/you", "the value stays");
  // A private copy: its folder is the Folder block's (clone_of); its own folder and shared files are More settings'.
  const c = clonePage();
  await openWs(c, "gitops-clone");
  lastPicker(c).pick("/home/you/work/other");
  c.box.putFail = apiErr(400, { error: 'profile "gitops-clone": clone_of is wrong', field: "clone_of" });
  await clickBtn(blockOf(c, "folder"), "Save");
  assert.deepStrictEqual(byCls(blockOf(c, "folder"), "pfv-bad").map((n) => n.dataset.pfvField), ["folder"]);
  clickBtn(blockOf(c, "folder"), "Discard");
  edit(c, "more");
  for (const [fieldPath, control] of [["default_cwd", "copy-dir"], ["clone_share[1]", "share"]]) {
    tick(c, "auto-return", !field(c, "auto-return").checked);
    c.box.putFail = apiErr(400, { error: "profile \"gitops-clone\": " + fieldPath + " is wrong", field: fieldPath });
    await clickBtn(blockOf(c, "more"), "Save");
    assert.deepStrictEqual(byCls(blockOf(c, "more"), "pfv-bad").map((n) => n.dataset.pfvField), [control], fieldPath);
    assert.deepStrictEqual(texts(blockOf(c, "more"), "pfv-ferr"), [fieldPath + " is wrong"], fieldPath);
  }
});

test("a Host project: Folder is one folder field; in More settings the private-copy card is off with the sentence saying why", async () => {
  const t = page();
  const pk = await openWs(t, "runbook-host");
  const ws = blockOf(t, "folder");
  assert.deepStrictEqual(byCls(ws, "pfv-flabel").map((n) => n.textContent), ["Folder", "New session opens on"]);
  assert.deepStrictEqual(texts(ws, "pfv-hint"), ["Where sessions start. A private copy needs a box.", "Runs as you, with your files, your network and your credentials."]);
  assert.strictEqual(field(t, "folder").value, "/home/you/runbooks");
  assert.deepStrictEqual(texts(ws, "pfv-fnote"), [], "a host has no box to give the next session");
  pk.pick("/home/you/notes");
  await clickBtn(blockOf(t, "folder"), "Save");
  assert.strictEqual(t.box.puts[0].default_cwd, "/home/you/notes");
  assert.strictEqual(t.box.puts[0].runtime, "host");
  edit(t, "more");
  const copy = field(t, "mode-copy");
  assert.strictEqual(copy.disabled, true);
  assert.ok(copy.parent.textContent.includes("Needs a box."));
  assert.ok(!/Applies to/.test(blockOf(t, "more").textContent));
  assert.strictEqual(field(t, "mode-folder").checked, true);
  assert.notStrictEqual(field(t, "mode-folder").disabled, true);
});

test("More settings where private copies are not available: the choice is hidden with the reason; a profile that already is a copy keeps both and the warning", async () => {
  const t = page({ cloneUnavailable: "Docker is not installed" });
  await openCopy(t);
  let ws = blockOf(t, "more");
  assert.strictEqual(byCls(ws, "pfv-card").length, 0);
  assert.ok(texts(ws, "pfv-hint").includes("Private copies are not available on this instance: Docker is not installed."));
  const c = clonePage({ cloneUnavailable: "Docker is not installed" });
  await openCopy(c, "gitops-clone");
  ws = blockOf(c, "more");
  assert.deepStrictEqual(texts(ws, "pfv-card-t"), ["Work in this folder", "Work on a private copy"]);
  assert.ok(texts(ws, "pfv-hint").includes("Private copies are not available on this instance (Docker is not installed). Sessions of this project will not start."));
  assert.strictEqual(field(c, "mode-copy").checked, true);
});

test("More settings on a private copy: it opens as one, and Work in this folder says the copy stays on disk and saves just the folder", async () => {
  const t = clonePage();
  await openCopy(t, "gitops-clone");
  const ws = blockOf(t, "more");
  assert.strictEqual(field(t, "mode-copy").checked, true);
  assert.strictEqual(field(t, "folder"), undefined, "the folder it copies is the Folder block's");
  assert.strictEqual(field(t, "copy-dir").value, "/home/you/box-clones/k8s-gitops");
  assert.strictEqual(field(t, "share").value, "CLAUDE.md\ndocs/a.md");
  assert.strictEqual(field(t, "auto-return").checked, false, "clone_no_auto_return is the stored opt-out");
  assert.ok(byCls(ws, "pfv-flabel").map((n) => n.textContent).includes("Where the copy is kept"));
  assert.ok(texts(ws, "pfv-hint").includes("CuliBox created it on the first session."));
  assert.deepStrictEqual(texts(ws, "pfv-fnote"), ["Saving gives the next session a new box. Running sessions keep theirs."]);
  assert.ok(byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden, "opened and not touched is no change");
  pickMode(t, "folder");
  assert.ok(texts(blockOf(t, "more"), "pfv-hint").includes("The private copy at ~/box-clones/k8s-gitops stays on disk with its work; this switch never deletes it."));
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  const body = t.box.puts[0];
  assert.strictEqual(body.default_cwd, "/home/you/work/k8s-gitops");
  for (const k of ["clone_of", "clone_share", "clone_no_auto_return"]) assert.strictEqual(body[k], undefined, k);
});

test("Folder on a private copy: share and the auto-return opt-out that were not touched are saved as stored", async () => {
  const t = clonePage();
  await openWs(t, "gitops-clone");
  lastPicker(t).pick("/home/you/work/other");
  await clickBtn(blockOf(t, "folder"), "Save");
  const body = t.box.puts[0];
  assert.strictEqual(body.clone_of, "/home/you/work/other");
  assert.strictEqual(body.default_cwd, "/home/you/box-clones/k8s-gitops", "the stored copy folder is not replaced by a suggestion");
  assert.deepStrictEqual(body.clone_share, ["CLAUDE.md", "docs/a.md"]);
  assert.strictEqual(body.clone_no_auto_return, true);
});

test("Folder: the picker is built for each draw of the form and released when the form goes", async () => {
  const t = page();
  const a = await openWs(t);
  segBtn(t, "host").click(); // a change that draws the form again
  const b = lastPicker(t);
  assert.deepStrictEqual([a.destroyed, b.destroyed], [true, false]);
  clickBtn(blockOf(t, "folder"), "Discard");
  assert.strictEqual(b.destroyed, true, "Discard");
  const c = await openWs(t);
  assert.strictEqual(c.destroyed, false);
  await t.box.pfvShow("runbook-host");
  assert.strictEqual(c.destroyed, true, "switching profile");
  await t.box.pfvShow("aws-ops");
  const d = await openWs(t);
  t.box.putFail = apiErr(400, { error: "nope", field: "default_cwd" });
  d.pick("/home/you/x");
  await clickBtn(blockOf(t, "folder"), "Save");
  assert.strictEqual(d.destroyed, true, "a refused save draws the form again, with a new picker");
  assert.strictEqual(lastPicker(t).destroyed, false);
  assert.strictEqual(t.box.pickers.filter((p) => !p.destroyed).length, 1, "exactly one is alive");
});

test("a refused save in another block opens Folder as a repair form with the error under its folder", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": default working dir cannot be contained: it is your home', field: "default_cwd" });
  await clickBtn(blockOf(t, "more"), "Save");
  assert.ok(blockOf(t, "folder").className.includes("pfv-editing"));
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-ferr"), ["default working dir cannot be contained: it is your home"]);
  assert.strictEqual(field(t, "folder").value, "/home/you/work/payments-api");
  assert.ok(byCls(blockOf(t, "more"), "pfv-top-err")[0].textContent.startsWith("Not saved: a folder in Folder needs a fix first."));
});

test("an editor in its own script registers through pfvRegisterEditor, once", () => {
  const t = page();
  assert.deepStrictEqual(Object.keys(t.run("PFV_EDITORS")).filter((k) => k !== "draft"), ["login", "folder", "access", "more"], "the four blocks, in load order");
  assert.throws(() => t.box.pfvRegisterEditor("login", {}), /registered twice: login/);
  assert.throws(() => t.box.pfvRegisterEditor("folder", {}), /registered twice: folder/);
});

test("every top-level name in pfv-workspace.js is unique across the page scripts", () => {
  const names = (src) => new Set([...src.matchAll(/^(?:async\s+)?(?:function\s+|const\s+|let\s+|var\s+)([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]));
  const mine = names(fs.readFileSync(path.join(STATIC, "pfv-workspace.js"), "utf8"));
  assert.ok(mine.size > 5);
  assert.ok([...mine].every((n) => /^(pfw|PFW_)/.test(n)), "every name is pfw/PFW_ prefixed: " + [...mine].join(", "));
  const clashes = [];
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js") && x !== "pfv-workspace.js")) {
    for (const n of names(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (mine.has(n)) clashes.push(n + " (" + f + ")");
  }
  assert.deepStrictEqual(clashes, []);
});

// --- Cloud and tokens, Also reachable (spec 5.3, 5.5; pfv-cloud.js) --------------------------------------------------------

const GH_READ = { actions: "read", checks: "read", contents: "read", pull_requests: "read", issues: "read", metadata: "read" };
const CLOUD_DOC = {
  name: "aws-ops", bin: "claude", runtime: "box", default_cwd: "/home/you/work/payments-api", options: { model: "claude-opus-5-5", effort: "high" },
  aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod", "sentry-staging"],
  github: { owners: [{ owner: "culiops", app: "acme-app", repos: ["payments-api"] }], egress_allow: ["extra.example.com"] },
  context_paths: ["/home/you/other-repo/docs"], egress_allow: ["api.example.com", "*.example.org"], rev: "r1",
};
const cloudView = (over) => view("aws-ops", Object.assign({
  default_cwd: "/home/you/work/payments-api", aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod", "sentry-staging"],
  github_owners: ["culiops"], github_repos: [{ owner: "culiops", repos: ["payments-api"] }], github_permissions: GH_READ,
  context_paths: ["/home/you/other-repo/docs"], egress_allow: ["api.example.com", "*.example.org"], network: "allowlist",
}, over));
const GH_PAT_ENTRY = { name: "gh-pat", provider: "github", hosts: [{ host: "api.github.com", port: 443 }] };
const cloudPage = (over, doc) => {
  const t = page(Object.assign({
    profiles: [PROFILES[0], cloudView(), PROFILES[2], PROFILES[3]],
    stEntries: [
      { name: "grafana-prod", prod: true, env: ["GRAFANA_SERVICE_ACCOUNT_TOKEN"], hosts: [{ host: "grafana.acme.example.com", port: 443 }] },
      { name: "sentry-staging", env: ["SENTRY_ACCESS_TOKEN"], hosts: [{ host: "sentry.io", port: 443 }] },
      GH_PAT_ENTRY,
    ],
  }, over));
  t.box.docs["aws-ops"] = Object.assign({}, CLOUD_DOC, doc);
  return t;
};
const rowsOf = (t, id) => byCls(blockOf(t, id), "pfv-row");
// readLine: a grant's line in the read view's Access block, by the words it starts with ("AWS staging-read").
const readLine = (t, start) => byCls(blockOf(t, "access"), "pfv-aval").find((p) => p.textContent.startsWith(start));
const rowFor = (t, id, kind, name) => rowsOf(t, id).find((r) => texts(r, "pfv-k")[0] === kind && (texts(r, "pfv-nm")[0] || "").startsWith(name));
const unsavedNote = (t) => byCls(t.els["pfv-in"], "pfv-unsaved")[0];
const optBtn = (t, id, title) => byCls(blockOf(t, id), "pfv-opt").find((b) => texts(b, "pfv-opt-t")[0].startsWith(title));
const setLevel = (t, key, level) => field(t, key).children.find((b) => b.dataset.segvalue === level).click();
const tick = (t, key, on) => { const cb = field(t, key); cb.checked = on; cb.onchange(); };
const saveBlock = (t, id) => clickBtn(blockOf(t, id), "Save");

test("Cloud and tokens edit: every grant is a row with Remove, the read view's words, and one note for the tokens", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const cloud = blockOf(t, "access");
  assert.ok(cloud.className.includes("pfv-editing"));
  assert.deepStrictEqual(rowsOf(t, "access").map((r) => texts(r, "pfv-k")[0]), ["AWS", "AWS", "GitHub", "Token", "Token", "Folder", "Website", "Website"], "the cloud rows, then the folders and domains");
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "prod-read"), "pfv-scope"), ["Read only. Write only after you grant a window."]);
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "prod-read"), "pfv-tag"), ["PROD"]);
  assert.deepStrictEqual(texts(rowFor(t, "access", "Token", "grafana-prod"), "pfv-tag"), ["production"]);
  for (const r of rowsOf(t, "access")) assert.strictEqual(byText(r, "button", "Remove").length, 1, "one Remove per row");
  assert.deepStrictEqual(texts(cloud, "pfv-tnote"), ["Long-lived; the agent can read it while it runs"], "the note comes once");
  assert.strictEqual(byText(cloud, "button", "+ Add access").length, 1);
  assert.ok(unsavedNote(t).hidden, "opening a form is no change");
  assert.strictEqual(t.box.puts.length, 0);
});

test("removing a row is pending until save and undo restores it", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const row = () => rowFor(t, "access", "AWS", "staging-read");
  byText(row(), "button", "Remove")[0].click();
  assert.ok(row().className.includes("pfv-removed"), "the row stays, struck through");
  assert.strictEqual(byText(row(), "button", "Undo").length, 1);
  assert.strictEqual(t.box.puts.length, 0, "nothing is sent until Save");
  assert.strictEqual(unsavedNote(t).hidden, false);
  byText(row(), "button", "Undo")[0].click();
  assert.ok(!row().className.includes("pfv-removed"));
  assert.ok(unsavedNote(t).hidden, "undone is no change");
  byText(row(), "button", "Remove")[0].click();
  assert.strictEqual(await saveBlock(t, "access"), true);
  const body = t.box.puts[0];
  assert.deepStrictEqual(body.aws_connections, ["prod-read"]);
  assert.deepStrictEqual(body.tokens, ["grafana-prod", "sentry-staging"]);
  assert.deepStrictEqual(body.github, CLOUD_DOC.github, "the binding goes back as it was, its extra hosts too");
  assert.deepStrictEqual(body.context_paths, ["/home/you/other-repo/docs"], "the other block's keys are untouched");
  assert.deepStrictEqual([body.rev, body.schema], ["r1", "sch-1"]);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
});

test("removing every token takes the token note with it; removing the GitHub row takes the binding", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  for (const name of ["grafana-prod", "sentry-staging"]) byText(rowFor(t, "access", "Token", name), "button", "Remove")[0].click();
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-tnote"), []);
  byText(rowFor(t, "access", "GitHub", "culiops"), "button", "Remove")[0].click();
  await saveBlock(t, "access");
  const body = t.box.puts[0];
  assert.ok(!("tokens" in body) && !("github" in body), "no tokens, no binding");
  assert.deepStrictEqual(body.aws_connections, ["prod-read", "staging-read"]);
});

test("a missing credential row can be removed and saves without it", async () => {
  const t = cloudPage({ awscEntries: [{ name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" }] });
  await t.box.pfvShow("aws-ops");
  const read = readLine(t, "AWS staging-read");
  assert.match(read.textContent, /^AWS staging-read · Not found in Credentials · Remove$/);
  byText(read, "button", "Remove")[0].click();
  // The link opens the block with the row removed, pending: never a silent save.
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"));
  assert.strictEqual(t.box.puts.length, 0);
  const row = rowFor(t, "access", "AWS", "staging-read");
  assert.ok(row.className.includes("pfv-removed"));
  assert.deepStrictEqual(texts(row, "pfv-miss"), ["Not found in Credentials"], "still the error colour's text");
  assert.strictEqual(byText(row, "button", "Remove").length, 0, "the open block has its Remove column, not the inline link");
  assert.strictEqual(byText(row, "button", "Undo").length, 1);
  assert.strictEqual(unsavedNote(t).hidden, false);
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["prod-read"]);
});

test("undoing the removal a read view link started leaves no change", async () => {
  const t = cloudPage({ awscEntries: [{ name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" }] });
  await t.box.pfvShow("aws-ops");
  byText(readLine(t, "AWS staging-read"), "button", "Remove")[0].click();
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Undo")[0].click();
  assert.ok(unsavedNote(t).hidden, "undo is what it says");
});

test("read view + Add access opens cloud in edit mode and asks for the picker", async () => {
  const t = cloudPage();
  const asked = [];
  // Whatever draws the picker, the page only asks for it, by block.
  t.box.pfvOpenPicker = (id) => { asked.push(id); };
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"));
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.deepStrictEqual(asked, ["access"]);
  assert.strictEqual(byText(t.els["pfv-in"], "button", "+ Add access").length, 1, "one + Add for the whole block");
  assert.strictEqual(byText(t.els["pfv-in"], "button", "+ Add folder or domain").length, 0);
});

test("read view + Add access opens the block with the picker open and focus in its filter", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 1);
  assert.strictEqual(Node.focused, byCls(blockOf(t, "access"), "pfv-pick-find")[0]);
  assert.strictEqual(t.run("pfvState").picker, "access");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-pick").length, 1);
});

test("+ Add is refused in place while another block holds changes, and asks for no picker", async () => {
  const t = cloudPage();
  const asked = [];
  t.box.pfvOpenPicker = (id) => { asked.push(id); };
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.deepStrictEqual(asked, []);
  assert.ok(!blockOf(t, "access").className.includes("pfv-editing"));
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-nudge"), ["Save or discard these changes first"]);
});

// --- the "+ Add" picker (spec 5.7; the mockup's `picker` state) ----------------------------------------------------------

// What the instance defines: a production connection that can write, a plain one, two more and one that uses the SSO role directly;
// tokens with and without a description, one with two hosts (one on a port that is not 443), and a GitHub one.
const PICK_AWS = [
  { name: "prod-read", prod: true, write_capable: true, account_id: "222222222222", region: "eu-west-1" },
  { name: "staging-read", account_id: "111111111111", region: "eu-west-1" },
  { name: "sandbox", account_id: "333333333333", region: "us-east-1" },
  { name: "sso-lab", mode: "sso_direct", account_id: "444444444444", region: "eu-west-1" },
];
const PICK_TOKENS = [
  { name: "grafana-prod", prod: true, description: "Grafana service account", env: ["GRAFANA_SERVICE_ACCOUNT_TOKEN"], hosts: [{ host: "grafana.acme.example.com", port: 443 }] },
  { name: "sentry-staging", env: ["SENTRY_ACCESS_TOKEN"], hosts: [{ host: "sentry.io", port: 443 }] },
  { name: "pagerduty", description: "PagerDuty read key", env: ["PAGERDUTY_TOKEN"], hosts: [{ host: "api.pagerduty.com", port: 443 }, { host: "events.pagerduty.com", port: 8443 }] },
  GH_PAT_ENTRY,
];
const pickPage = (over, doc) => cloudPage(Object.assign({ awscEntries: PICK_AWS, stEntries: PICK_TOKENS }, over), doc);
const openPicker = async (t) => { await t.box.pfvShow("aws-ops"); clickBtn(blockOf(t, "access"), "+ Add access"); };
const popOf = (t, id) => byCls(blockOf(t, id || "access"), "pfv-pick")[0];
const optsOf = (t, id) => byCls(blockOf(t, id || "access"), "pfv-opt");
const optName = (b) => texts(b, "pfv-opt-t")[0];
const groupsOf = (t) => byCls(popOf(t), "pfv-pick-grp");
// What the user can see of the options: neither the option nor its group is hidden.
const shownOpts = (t) => groupsOf(t).filter((g) => !g.hidden).flatMap((g) => byCls(g, "pfv-opt")).filter((o) => !o.hidden).map(optName);
// A click on the document, as the page's listeners get it.
const docClick = (t, target) => (t.doc.listeners.click || []).forEach((f) => f({ target }));

test("the + Add picker is a dialog under its link: a filter, then AWS connections, GitHub and Tokens, each ending in what creates the missing thing", async () => {
  const t = pickPage();
  await openPicker(t);
  const pop = popOf(t);
  assert.strictEqual(pop.getAttribute("role"), "dialog");
  assert.strictEqual(pop.getAttribute("aria-label"), "Add access");
  const link = field(t, "add");
  assert.strictEqual(link.getAttribute("aria-expanded"), "true");
  assert.strictEqual(link.getAttribute("aria-haspopup"), "dialog");
  assert.strictEqual(link.parent, pop.parent, "the popover hangs on the link's own wrapper, so it sits under it");
  const filter = byCls(pop, "pfv-pick-find")[0];
  assert.strictEqual(filter.getAttribute("placeholder"), "Filter access");
  assert.strictEqual(filter.getAttribute("aria-label"), "Filter access");
  assert.strictEqual(Node.focused, filter, "focus starts in the filter");
  assert.deepStrictEqual(groupsOf(t).map((g) => texts(g, "menu-label")[0]), ["AWS connections", "GitHub", "Tokens", "Folders and websites"]);
  assert.deepStrictEqual(groupsOf(t).map((g) => byCls(g, "pfv-opt").map(optName)), [
    ["prod-read PROD", "staging-read", "sandbox", "sso-lab", "New AWS connection…"],
    ["Another org or user", "New GitHub App…"],
    ["grafana-prod production", "sentry-staging", "pagerduty", "gh-pat", "New service token…"],
    ["Folder it can read", "Website"],
  ]);
  assert.deepStrictEqual(texts(popOf(t), "pfv-pick-note"), ["Tokens are long-lived, and the agent can read them while it runs."]);
  assert.strictEqual(t.run("pfvState").picker, "access");
  assert.strictEqual(t.box.puts.length, 0);
});

test("picker sub-line says full access from full_access only, never from a gate state (#374)", async () => {
  const t = pickPage({ awscEntries: [
    { name: "full-lab", mode: "sso_direct", full_access: true, account_id: "123456789012", region: "eu-west-1" },
    { name: "gated-lab", mode: "sso_direct", state: "not_read_only", account_id: "123456789012", region: "eu-west-1" },
  ] });
  await openPicker(t);
  const sub = (name) => texts(optsOf(t).find((b) => optName(b).startsWith(name)), "pfv-opt-s");
  assert.deepStrictEqual(sub("full-lab"), ["account 123456789012, eu-west-1. Full access: no read-only default, no write window."]);
  assert.deepStrictEqual(sub("gated-lab"), ["account 123456789012, eu-west-1. Read only. Uses the SSO role directly."]);
  const red = (name) => texts(optsOf(t).find((b) => optName(b).startsWith(name)), "c-red");
  assert.deepStrictEqual(red("full-lab"), ["Full access: no read-only default, no write window"], "the label is in the danger tone");
  assert.deepStrictEqual(red("gated-lab"), []);
});

test("a bound full-access connection's row says the label in the danger tone, read and edit (#374)", async () => {
  const t = cloudPage({ awscEntries: [
    { name: "prod-read", mode: "sso_direct", full_access: true, account_id: "222222222222", region: "eu-west-1" },
    { name: "staging-read", mode: "sso_direct", state: "not_read_only", account_id: "111111111111", region: "eu-west-1" },
  ] });
  await t.box.pfvShow("aws-ops");
  const check = (when) => {
    assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "prod-read"), "c-red"), ["Full access: no read-only default, no write window"], when);
    assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "staging-read"), "c-red"), [], when + ": a gate state never makes it");
  };
  // The read view's one line says it with a small first letter, still red.
  assert.deepStrictEqual(texts(readLine(t, "AWS prod-read"), "c-red"), ["full access: no read-only default, no write window"]);
  assert.deepStrictEqual(texts(readLine(t, "AWS staging-read"), "c-red"), []);
  edit(t, "access");
  check("edit");
  // A row pending removal mutes its red label, as it mutes the PROD tag.
  const css = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  assert.match(css, /#pfv \.pfv-removed \.c-red \{ color: var\(--muted\); \}/);
});

test("picker sub-line shows account and region, what the connection can do, a token's description and hosts", async () => {
  const t = pickPage();
  await openPicker(t);
  const sub = (name) => texts(optsOf(t).find((b) => optName(b).startsWith(name)), "pfv-opt-s");
  assert.deepStrictEqual(sub("prod-read"), ["account 222222222222, eu-west-1. Read only; write after a granted window"]);
  assert.deepStrictEqual(sub("staging-read"), ["account 111111111111, eu-west-1. Read only"]);
  assert.deepStrictEqual(sub("sandbox"), ["account 333333333333, us-east-1. Read only"]);
  assert.deepStrictEqual(sub("sso-lab"), ["account 444444444444, eu-west-1. Read only. Uses the SSO role directly."], "the SSO-direct words of the read view's row");
  assert.deepStrictEqual(sub("grafana-prod"), ["Grafana service account, grafana.acme.example.com"]);
  assert.deepStrictEqual(sub("sentry-staging"), ["sentry.io"], "no description: just the hosts");
  assert.deepStrictEqual(sub("pagerduty"), ["PagerDuty read key, api.pagerduty.com, events.pagerduty.com:8443"], "a port that is not 443 is shown");
  assert.deepStrictEqual(sub("Another org or user"), ["Through the GitHub App: 1-hour tokens, read only unless you change it"]);
  assert.deepStrictEqual(sub("New AWS connection…"), ["Set it up in Credentials without leaving this page"]);
  assert.deepStrictEqual(sub("New GitHub App…"), ["Install the App on an org, or paste a personal access token"]);
  assert.deepStrictEqual(sub("New service token…"), ["Kept in the encrypted credential store"]);
  assert.deepStrictEqual(texts(optsOf(t).find((b) => optName(b).startsWith("prod-read")), "pfv-tag"), ["PROD"]);
  assert.deepStrictEqual(texts(optsOf(t).find((b) => optName(b).startsWith("grafana-prod")), "pfv-tag"), ["production"]);
  // A connection the instance has no account or region for says only what it can do.
  const bare = pickPage({ awscEntries: [{ name: "bare" }] });
  await openPicker(bare);
  assert.deepStrictEqual(texts(optsOf(bare).find((b) => optName(b) === "bare"), "pfv-opt-s"), ["Read only"]);
});

test("picker marks names already bound as Added and they cannot be picked", async () => {
  const t = pickPage();
  await openPicker(t);
  const added = optsOf(t).filter((b) => texts(b, "pfv-opt-r").length > 0);
  assert.deepStrictEqual(added.map(optName), ["prod-read PROD", "staging-read", "grafana-prod production", "sentry-staging"], "what the profile holds already, drawn rather than left out");
  for (const b of added) {
    assert.deepStrictEqual(texts(b, "pfv-opt-r"), ["Added"]);
    assert.strictEqual(b.disabled, true);
    assert.strictEqual(b.onclick, undefined, "a disabled option does nothing");
  }
  const free = optsOf(t).filter((b) => !added.includes(b));
  assert.ok(free.every((b) => b.disabled !== true), "everything else can be picked");
  // A name that was only just picked counts as added too.
  optBtn(t, "access", "sandbox").click();
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(optBtn(t, "access", "sandbox").disabled, true);
  assert.deepStrictEqual(texts(optBtn(t, "access", "sandbox"), "pfv-opt-r"), ["Added"]);
});

test("picking adds a pending row: the connection or token, with the read view's words, saved only with Save", async () => {
  const t = pickPage();
  await openPicker(t);
  optBtn(t, "access", "sandbox").click();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0, "picking closes the picker");
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "sandbox"), "pfv-rsub"), ["account 333333333333, us-east-1"]);
  assert.strictEqual(Node.focused, field(t, "rm:aws:sandbox"), "focus goes to the new row");
  assert.strictEqual(unsavedNote(t).hidden, false);
  assert.strictEqual(t.box.puts.length, 0);
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "pagerduty").click();
  assert.ok(rowFor(t, "access", "Token", "pagerduty"));
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["prod-read", "sandbox", "staging-read"]);
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod", "pagerduty", "sentry-staging"]);
});

test("a row pending removal stays pickable: picking it takes the removal back", async () => {
  const t = pickPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(unsavedNote(t).hidden, false);
  clickBtn(blockOf(t, "access"), "+ Add access");
  const opt = optBtn(t, "access", "staging-read");
  assert.strictEqual(opt.disabled, false, "it is not bound while its removal is pending");
  assert.deepStrictEqual(texts(opt, "pfv-opt-r"), []);
  opt.click();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-removed").length, 0, "the row is back, not struck");
  assert.strictEqual(rowsOf(t, "access").filter((r) => (texts(r, "pfv-nm")[0] || "").startsWith("staging-read")).length, 1, "and not listed twice");
  assert.ok(unsavedNote(t).hidden, "nothing is left to save");
});

test("the GitHub option adds an owner row; with only a token to sign in with it says what a token does", async () => {
  const t = pickPage();
  await openPicker(t);
  optBtn(t, "access", "Another org or user").click();
  assert.strictEqual(field(t, "gh:1:pick").value, "app:acme-app", "the first login is preselected");
  assert.strictEqual(Node.focused, field(t, "gh:1:owner"));
  const tok = pickPage({ ghApps: [] });
  await openPicker(tok);
  const gh = optBtn(tok, "access", "Another org or user");
  assert.deepStrictEqual(texts(gh, "pfv-opt-s"), ["A personal access token is not narrowed by CuliBox: it reaches whatever the token allows."], "the App's words would not be true here");
  gh.click();
  assert.strictEqual(field(tok, "gh:1:pick").value, "token:gh-pat");
});

test("with nothing to sign in to GitHub with, the picker says so and still offers to create it", async () => {
  const t = pickPage({ ghApps: [], stEntries: PICK_TOKENS.slice(0, 3) });
  await openPicker(t);
  const gh = groupsOf(t)[1];
  assert.deepStrictEqual(byCls(gh, "pfv-opt").map(optName), ["New GitHub App…"], "an option nobody can use is not drawn");
  assert.deepStrictEqual(texts(gh, "pfv-pick-note"), ["No GitHub App or token is defined yet."]);
});

test("while the profile has the old-style AWS setting the picker says why AWS cannot be added, and offers it once that is removed", async () => {
  const t = legacyPage();
  t.box.awscEntries = PICK_AWS;
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "+ Add access");
  const aws = () => groupsOf(t)[0];
  assert.deepStrictEqual(byCls(aws(), "pfv-opt").map(optName), [], "the server takes the old-style setting or saved connections, never both");
  assert.deepStrictEqual(texts(aws(), "pfv-pick-note"), ["Move the old-style AWS setting to a saved connection, or remove it, before adding connections."]);
  assert.strictEqual(optBtn(t, "access", "New AWS connection…"), undefined, "a connection made now could not be saved with it");
  assert.deepStrictEqual(groupsOf(t).slice(1).map((g) => texts(g, "menu-label")[0]), ["GitHub", "Tokens", "Folders and websites"], "the rest is unaffected");
  // Taking the setting away (pending, like any removal) frees AWS in the same edit.
  byText(rowFor(t, "access", "AWS", "Old-style AWS setting"), "button", "Remove")[0].click();
  assert.strictEqual(t.run("pfvState").picker, "access", "the picker stays open under the row");
  assert.deepStrictEqual(byCls(aws(), "pfv-opt").map(optName), ["prod-read PROD", "staging-read", "sandbox", "sso-lab", "New AWS connection…"]);
  assert.deepStrictEqual(texts(aws(), "pfv-pick-note"), []);
});

test("the filter narrows the options by name and by sub-line, hides a group with nothing left, and says when nothing matches", async () => {
  const t = pickPage();
  await openPicker(t);
  const filter = byCls(popOf(t), "pfv-pick-find")[0];
  const none = () => byCls(popOf(t), "pfv-pick-none")[0];
  const all = shownOpts(t);
  assert.strictEqual(all.length, 14, "every option and every create item, and the folder and website kinds");
  assert.strictEqual(none().hidden, true);
  typeInto(filter, "prod");
  assert.deepStrictEqual(shownOpts(t), ["prod-read PROD", "grafana-prod production"], "by name");
  assert.strictEqual(groupsOf(t)[3].hidden, true, "Folders and websites has nothing left either");
  assert.strictEqual(groupsOf(t)[1].hidden, true, "GitHub has nothing left");
  typeInto(filter, "SENTRY.io");
  assert.deepStrictEqual(shownOpts(t), ["sentry-staging"], "by sub-line, whatever the case");
  typeInto(filter, "us-east");
  assert.deepStrictEqual(shownOpts(t), ["sandbox"]);
  typeInto(filter, "  zzz ");
  assert.deepStrictEqual(shownOpts(t), []);
  assert.strictEqual(none().hidden, false);
  assert.deepStrictEqual(texts(popOf(t), "pfv-pick-none"), ["Nothing matches."]);
  typeInto(filter, "");
  assert.deepStrictEqual(shownOpts(t), all);
  assert.strictEqual(none().hidden, true);
  assert.ok(groupsOf(t).every((g) => g.hidden !== true));
  assert.ok(unsavedNote(t).hidden, "typing in the filter is no change");
  assert.strictEqual(t.box.puts.length, 0);
});

test("what was typed in the filter survives the form being drawn again, and is gone when the picker is opened anew", async () => {
  const t = pickPage();
  await openPicker(t);
  typeInto(byCls(popOf(t), "pfv-pick-find")[0], "sand");
  t.run("pfvRedrawForm(pfvState.edits.access)");
  const filter = byCls(popOf(t), "pfv-pick-find")[0];
  assert.strictEqual(filter.value, "sand");
  assert.deepStrictEqual(shownOpts(t), ["sandbox"]);
  assert.strictEqual(Node.focused, filter, "and focus is still in it");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(byCls(popOf(t), "pfv-pick-find")[0].value, "");
  assert.strictEqual(shownOpts(t).length, 14);
});

// The popover is what holds the page's scroll height when the block is the last on the page. Options that the filter hides would
// shorten it, the page would scroll back under the user's hands, and the filter and the link would move down while it is typed in.
const PICK_MIN = "--pfv-pick-min";
const pickMin = (t) => byCls(popOf(t), "pfv-pick-list")[0].style.props[PICK_MIN];

test("the filter does not move while it is typed in: the list keeps the height it had when the picker opened", async () => {
  const t = pickPage();
  await openPicker(t);
  assert.strictEqual(pickMin(t), "700px", "14 options at 50px each, measured once the picker is drawn");
  const filter = byCls(popOf(t), "pfv-pick-find")[0];
  typeInto(filter, "prod");
  assert.strictEqual(byCls(popOf(t), "pfv-pick-list")[0].offsetHeight, 100, "the options that are shown take less room");
  assert.strictEqual(pickMin(t), "700px", "but the list may not get shorter");
  typeInto(filter, "zzz");
  assert.strictEqual(pickMin(t), "700px");
  typeInto(filter, "");
  assert.strictEqual(pickMin(t), "700px");
  // The form drawn again while the picker is open keeps it.
  typeInto(byCls(popOf(t), "pfv-pick-find")[0], "sand");
  t.run("pfvRedrawForm(pfvState.edits.access)");
  assert.strictEqual(pickMin(t), "700px");
});

test("the height is measured when the picker is opened, not remembered from the last time", async () => {
  const t = legacyPage();
  t.box.awscEntries = PICK_AWS;
  t.box.stEntries = PICK_TOKENS;
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(pickMin(t), "450px", "9 options while the old-style setting hides AWS");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  byText(rowFor(t, "access", "AWS", "Old-style AWS setting"), "button", "Remove")[0].click();
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(pickMin(t), "700px", "14 now");
});

// A Tab that moves focus out of the popover closes it (it would stay open over the block's footer and Save); focus is where the user tabbed.
const pressTab = (t, shift) => {
  const pop = popOf(t);
  const ev = { key: "Tab", shiftKey: shift === true, target: Node.focused, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
  for (const f of pop.handlers.keydown || []) f(ev);
  return ev;
};

test("Tab out of the popover closes it and focus stays where the user tabbed; Tab inside it does not", async () => {
  const t = pickPage();
  await openPicker(t);
  // Tab from the filter to the first option, then on: inside the popover.
  pressTab(t);
  optsOf(t).find((b) => !b.disabled).focus();
  await settle();
  assert.strictEqual(t.run("pfvState").picker, "access", "focus is still in the popover");
  // From the last option to Cancel: out.
  const last = optsOf(t).filter((b) => !b.disabled).pop();
  last.focus();
  const ev = pressTab(t);
  assert.strictEqual(ev.defaultPrevented, false, "the browser does the move, the popover only follows it");
  const cancel = byText(blockOf(t, "access"), "button", "Cancel")[0];
  cancel.focus();
  await settle();
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0, "it no longer covers the footer");
  assert.strictEqual(Node.focused, cancel, "focus is not pulled back to the + Add link");
  assert.strictEqual(field(t, "add").getAttribute("aria-expanded"), "false");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"), "the block stays open");
  assert.ok(unsavedNote(t).hidden, "closing is no change");
});

test("Shift+Tab from the filter to the + Add link closes the popover with focus on the link", async () => {
  const t = pickPage();
  await openPicker(t);
  pressTab(t, true);
  field(t, "add").focus();
  await settle();
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(Node.focused, field(t, "add"), "where the user tabbed");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0);
});

test("Tab out of a field the form draws again keeps focus on that field", async () => {
  const t = pickPage();
  await openPicker(t);
  pressTab(t);
  // Focus lands on a control the redraw replaces (a row's Remove): the form is drawn again with focus kept on it by its key.
  const rm = field(t, "rm:token:grafana-prod");
  rm.focus();
  await settle();
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(Node.focused, field(t, "rm:token:grafana-prod"), "the new node for the same control");
});

test("a Tab that leaves nothing to do after the popover is gone changes nothing", async () => {
  const t = pickPage();
  await openPicker(t);
  pressTab(t);
  assert.strictEqual(t.box.pageLeaveHook("esc"), false, "Esc closed it before the timer ran");
  const at = Node.focused;
  await settle();
  assert.strictEqual(Node.focused, at);
  assert.strictEqual(t.run("pfvState").picker, "");
});

test("the create items call the Credentials drawer for their kind, once there is one, and close the picker", async () => {
  const t = pickPage();
  const asked = [];
  t.box.pfvOpenDrawer = (kind) => { asked.push(kind); };
  await openPicker(t);
  optBtn(t, "access", "New AWS connection…").click();
  assert.deepStrictEqual(asked, ["aws"]);
  assert.strictEqual(t.run("pfvState").picker, "", "the drawer takes over");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "New GitHub App…").click();
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "New service token…").click();
  assert.deepStrictEqual(asked, ["aws", "github", "token"]);
  assert.ok(unsavedNote(t).hidden, "creating is not picking: no row is added here");
});

test("a create item the page has no drawer for does nothing: the choice stays as it was", async () => {
  const t = pickPage();
  await openPicker(t);
  const rows = rowsOf(t, "access").length;
  for (const title of ["New AWS connection…", "New GitHub App…", "New service token…"]) optBtn(t, "access", title).click();
  assert.strictEqual(t.run("pfvState").picker, "access", "the picker is as it was");
  assert.strictEqual(rowsOf(t, "access").length, rows);
  assert.ok(unsavedNote(t).hidden);
  assert.deepStrictEqual(t.calls.filter((c) => /^(POST|PUT)/.test(c)), []);
});

test("a click outside the open picker closes it and leaves focus where the click put it; a click inside, or on its link, does not", async () => {
  const t = pickPage();
  await openPicker(t);
  docClick(t, byCls(popOf(t), "pfv-pick-find")[0]);
  assert.strictEqual(t.run("pfvState").picker, "access", "inside");
  docClick(t, optBtn(t, "access", "New service token…"));
  assert.strictEqual(t.run("pfvState").picker, "access", "on an option");
  docClick(t, field(t, "add"));
  assert.strictEqual(t.run("pfvState").picker, "access", "on its own link: the link toggles it");
  const elsewhere = field(t, "rm:aws:prod-read");
  elsewhere.focus();
  docClick(t, elsewhere);
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0);
  assert.strictEqual(Node.focused, field(t, "rm:aws:prod-read"), "not pulled back to the + Add link");
  assert.ok(unsavedNote(t).hidden, "closing is no change");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"), "the block stays open");
});

test("Esc in the filter closes the picker only and gives focus back to the link; typed text goes with it", async () => {
  const t = pickPage();
  await openPicker(t);
  typeInto(byCls(popOf(t), "pfv-pick-find")[0], "pro");
  assert.strictEqual(t.run("pfvEscTarget()"), "picker");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0);
  assert.strictEqual(Node.focused, field(t, "add"));
  assert.strictEqual(field(t, "add").getAttribute("aria-expanded"), "false");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"));
  assert.strictEqual(t.box.pageLeaveHook("esc"), true, "the next Esc is the page's");
});

test("+ Add access ends with Folders and websites: the two kinds, each an input row", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  const grp = groupsOf(t).find((g) => texts(g, "menu-label")[0] === "Folders and websites");
  assert.deepStrictEqual(byCls(grp, "pfv-opt").map(optName), ["Folder it can read", "Website"]);
  assert.deepStrictEqual(byCls(grp, "pfv-opt").map((b) => texts(b, "pfv-opt-s")[0]), [
    "Read only, at the same path inside the box. Never list a folder holding secrets: files named like .env*, *.pem, *.key, id_*, credentials*, *.tfstate, *.tfvars, kubeconfig and similar.",
    "A hostname or *.example.com, over HTTPS",
  ]);
  assert.strictEqual(t.box.puts.length, 0);
  optBtn(t, "access", "Website").click();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-opt").length, 0, "picking closes it");
  assert.strictEqual(Node.focused, field(t, "domain:2"), "focus goes to the new row's input");
  assert.strictEqual(unsavedNote(t).hidden, true, "a row that is still empty is no change");
  field(t, "domain:2").value = "api.example.net"; field(t, "domain:2").oninput();
  assert.strictEqual(unsavedNote(t).hidden, false, "typing in it is");
  assert.strictEqual(t.box.puts.length, 0);
});

// --- #388: pfvAllowHost, the Access tab's "Open <profile> with <host> filled in" ----------------------------------------------

test("pfvAllowHost opens Settings on the profile's Also reachable with the host in a new unsaved row; nothing is saved until Save", async () => {
  const t = cloudPage();
  assert.strictEqual(await t.box.pfvAllowHost("aws-ops", "new.example.com"), "added");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("openSettings")), ["openSettings:manage"]);
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  const domains = rowsOf(t, "access").filter((r) => ["Website"].includes(texts(r, "pfv-k")[0]));
  assert.strictEqual(domains.length, 3, "the two it has and the new one");
  const at = field(t, "domain:2");
  assert.strictEqual(at.value, "new.example.com");
  assert.strictEqual(Node.focused, at, "the new row has the keyboard");
  assert.strictEqual(unsavedNote(t).hidden, false, "a filled row is a pending change");
  assert.strictEqual(t.box.puts.length, 0, "nothing is saved by opening it");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.com", "*.example.org", "new.example.com"]);
});

test("pfvAllowHost from another profile shows the asked one first", async () => {
  const t = cloudPage();
  await t.box.pfvShow("infra-terraform");
  assert.strictEqual(await t.box.pfvAllowHost("aws-ops", "new.example.com"), "added");
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.strictEqual(field(t, "domain:2").value, "new.example.com");
});

test("pfvAllowHost is refused, and nothing is overwritten, while a block holds unsaved changes", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(await t.box.pfvAllowHost("aws-ops", "new.example.com"), "refused");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["access"], "the other block was not replaced");
  assert.ok(rowFor(t, "access", "AWS", "staging-read").className.includes("pfv-removed"), "the pending removal is still there");
  assert.strictEqual(t.run("pfvState").edits.access.nudge, true, "the page's own refusal shows");
  // The Also reachable block itself, opened and changed: the same.
  const u = cloudPage();
  await u.box.pfvShow("aws-ops");
  clickBtn(blockOf(u, "access"), "+ Add access");
  optBtn(u, "access", "Website").click();
  field(u, "domain:2").value = "typed.example.com"; field(u, "domain:2").oninput();
  assert.strictEqual(await u.box.pfvAllowHost("aws-ops", "new.example.com"), "refused");
  assert.strictEqual(field(u, "domain:2").value, "typed.example.com");
  assert.strictEqual(field(u, "domain:3"), undefined, "no row added");
  assert.strictEqual(u.box.puts.length, 0);
});

test("pfvAllowHost: a host the profile already holds adds no second row; a profile that cannot be edited is refused", async () => {
  const t = cloudPage();
  assert.strictEqual(await t.box.pfvAllowHost("aws-ops", "api.example.com"), "present");
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.strictEqual(field(t, "domain:2"), undefined);
  assert.strictEqual(unsavedNote(t).hidden, true);
  const r = cloudPage();
  assert.strictEqual(await r.box.pfvAllowHost("claude", "new.example.com"), "refused", "the built-in profile is read-only");
  assert.strictEqual(r.box.puts.length, 0);
  assert.strictEqual(await r.box.pfvAllowHost("", "x.example.com"), "refused");
  assert.strictEqual(await r.box.pfvAllowHost("aws-ops", ""), "refused");
});

test("pfvAllowHost: the host is a value of the input, never markup", async () => {
  const t = cloudPage();
  await t.box.pfvAllowHost("aws-ops", "<img src=x onerror=alert(1)>.example.com");
  assert.strictEqual(field(t, "domain:2").value, "<img src=x onerror=alert(1)>.example.com");
  assert.strictEqual(t.els["pfv-in"].all((n) => n.tag === "img").length, 0);
});

// --- #428: pfvAddFolder, the VM folders page's "Use in a project…" --------------------------------------------------------

test("pfvAddFolder opens Settings on the project's Also reachable with the path in a new unsaved Folder row; nothing is saved until Save", async () => {
  const t = cloudPage();
  assert.strictEqual(await t.box.pfvAddFolder("aws-ops", "/Users/me/notes"), "added");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("openSettings")), ["openSettings:manage"]);
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  const folders = rowsOf(t, "access").filter((r) => texts(r, "pfv-k")[0] === "Folder");
  assert.strictEqual(folders.length, 2, "the one it has and the new one");
  const at = field(t, "folder:1");
  assert.strictEqual(at.value, "/Users/me/notes");
  assert.strictEqual(Node.focused, at, "the new row has the keyboard");
  assert.strictEqual(unsavedNote(t).hidden, false, "a filled row is a pending change");
  assert.strictEqual(t.box.puts.length, 0, "nothing is saved by opening it");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].context_paths, ["/home/you/other-repo/docs", "/Users/me/notes"]);
});

test("pfvAddFolder from another project shows the asked one first", async () => {
  const t = cloudPage();
  await t.box.pfvShow("infra-terraform");
  assert.strictEqual(await t.box.pfvAddFolder("aws-ops", "/Users/me/notes"), "added");
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.strictEqual(field(t, "folder:1").value, "/Users/me/notes");
});

test("pfvAddFolder is refused, and nothing is overwritten, while a block holds unsaved changes", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(await t.box.pfvAddFolder("aws-ops", "/Users/me/notes"), "refused");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["access"], "the other block was not replaced");
  assert.ok(rowFor(t, "access", "AWS", "staging-read").className.includes("pfv-removed"), "the pending removal is still there");
  assert.strictEqual(t.run("pfvState").edits.access.nudge, true, "the page's own refusal shows");
  const u = cloudPage();
  await u.box.pfvShow("aws-ops");
  clickBtn(blockOf(u, "access"), "+ Add access");
  optBtn(u, "access", "Folder").click();
  field(u, "folder:1").value = "/typed/by/hand"; field(u, "folder:1").oninput();
  assert.strictEqual(await u.box.pfvAddFolder("aws-ops", "/Users/me/notes"), "refused");
  assert.strictEqual(field(u, "folder:1").value, "/typed/by/hand", "the edit is kept");
  assert.strictEqual(field(u, "folder:2"), undefined, "no row added");
  assert.strictEqual(u.box.puts.length, 0);
});

test("pfvAddFolder: a path the project already lists adds no second row; a project that cannot be edited is refused", async () => {
  const t = cloudPage();
  assert.strictEqual(await t.box.pfvAddFolder("aws-ops", "/home/you/other-repo/docs"), "present");
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.strictEqual(field(t, "folder:1"), undefined);
  assert.strictEqual(unsavedNote(t).hidden, true);
  const r = cloudPage();
  assert.strictEqual(await r.box.pfvAddFolder("claude", "/Users/me/notes"), "refused", "the built-in project is read-only");
  assert.strictEqual(r.box.puts.length, 0);
  assert.strictEqual(await r.box.pfvAddFolder("", "/Users/me/notes"), "refused");
  assert.strictEqual(await r.box.pfvAddFolder("aws-ops", "  "), "refused");
});

test("pfvAddFolder: the path is a value of the input, never markup", async () => {
  const t = cloudPage();
  await t.box.pfvAddFolder("aws-ops", "/Users/me/<img src=x onerror=alert(1)>");
  assert.strictEqual(field(t, "folder:1").value, "/Users/me/<img src=x onerror=alert(1)>");
  assert.strictEqual(t.els["pfv-in"].all((n) => n.tag === "img").length, 0);
});

// --- #428: a readable path the box VM cannot see says so under its row ----------------------------------------------------------

// A page on a Mac whose VM answers per path; the timers are the test's (the 400 ms pause after an edit).
function vmPage(answers, over) {
  const timers = [];
  const t = cloudPage(Object.assign({
    vmFoldersOn: true,
    vmCheck: (p) => (answers[p] instanceof Error ? (() => { throw answers[p]; })() : answers[p] || { state: "shared", read_only: false }),
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: (id) => { if (timers[id - 1]) timers[id - 1].gone = true; },
  }, over));
  t.timers = timers;
  t.pause = async () => { for (const x of timers.splice(0)) if (!x.gone) await x.fn(); await settle(); await settle(); };
  // The link's home is safetyhome.js's (its own tests); here it is what the link was asked to open.
  t.links = t.box.__links = [];
  t.run("openSafetyHome = async (state, ctx) => { __links.push([state, ctx]); return true; }");
  return t;
}
const vmLines = (t) => byCls(blockOf(t, "access"), "vmrp-line");
const DOCS_PATH = "/home/you/other-repo/docs";

test("a stored readable path the VM cannot see: the #424 sentence and Share this folder… under its row, read only", async () => {
  const t = vmPage({ [DOCS_PATH]: { state: "not_shared", read_only: false } });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  await settle();
  const row = rowFor(t, "access", "Folder", DOCS_PATH);
  assert.deepStrictEqual(byCls(row, "vmrp-line").map((l) => l.textContent), [DOCS_PATH + " is not shared with the box VM, so a box can’t read it.Share this folder…"]);
  byText(row, "button", "Share this folder…")[0].click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.links)), [["vmfolder", { path: DOCS_PATH, mode: "ro", from: "settings" }]]);
});

test("a stored readable path that is pending: the pending sentence, and the link opens the list with no add card", async () => {
  const t = vmPage({ [DOCS_PATH]: { state: "pending", read_only: false } });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  await settle();
  assert.deepStrictEqual(vmLines(t).map((l) => byCls(l, "vmrp-t")[0].textContent), [DOCS_PATH + " was added to the box VM folders but not applied yet, so a box can’t read it."]);
  byText(vmLines(t)[0], "button", "Open VM folders")[0].click();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.links)), [["vmfolder", { path: "", from: "settings" }]]);
});

test("a readable path the VM sees draws no line; neither does a Linux page, and Linux asks nothing", async () => {
  const t = vmPage({});
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  await settle();
  assert.deepStrictEqual(t.box.vmChecks, [DOCS_PATH], "asked once");
  assert.strictEqual(vmLines(t).length, 0);
  const l = vmPage({ [DOCS_PATH]: { state: "not_shared" } }, { vmFoldersOn: false });
  await l.box.pfvShow("aws-ops");
  edit(l, "access");
  await settle();
  assert.deepStrictEqual(l.box.vmChecks, []);
  assert.strictEqual(vmLines(l).length, 0);
});

test("a check that fails draws nothing, no error and does not stop the form", async () => {
  const t = vmPage({ [DOCS_PATH]: new Error("VM busy") });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  await settle();
  assert.strictEqual(vmLines(t).length, 0);
  assert.deepStrictEqual(byCls(blockOf(t, "access"), "pfv-ferr").map((n) => n.textContent), []);
  assert.deepStrictEqual(t.box.toasts, []);
  assert.ok(rowFor(t, "access", "Folder", DOCS_PATH), "the row is still drawn");
});

test("a folder being added: asked 400 ms after the last keystroke, not before; the old line goes at once; a relative path is not asked", async () => {
  const NEW = "/Users/me/notes";
  const t = vmPage({ [NEW]: { state: "not_shared" } });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  await t.pause();
  t.box.vmChecks.length = 0;
  const type = (v) => { field(t, "folder:1").value = v; field(t, "folder:1").oninput(); };
  type("/Users/me/not");
  type(NEW);
  assert.deepStrictEqual(t.timers.map((x) => x.ms), [400, 400]);
  assert.deepStrictEqual(t.box.vmChecks, [], "nothing asked while typing");
  await t.pause();
  assert.deepStrictEqual(t.box.vmChecks, [NEW], "only the last text is asked");
  assert.deepStrictEqual(vmLines(t).map((l) => byCls(l, "vmrp-t")[0].textContent), [NEW + " is not shared with the box VM, so a box can’t read it."]);
  type(NEW + "x");
  assert.strictEqual(vmLines(t).length, 0, "the line was for other text");
  type("relative/dir");
  await t.pause();
  assert.deepStrictEqual(t.box.vmChecks, [NEW], "a relative path is never asked");
  type(NEW);
  await t.pause();
  assert.deepStrictEqual(t.box.vmChecks, [NEW], "the same path again comes from the cache");
  assert.strictEqual(vmLines(t).length, 1);
});

test("a folder added from the VM folders page (Use in a project…) is checked when its row is drawn", async () => {
  const t = vmPage({ "/Users/me/notes": { state: "not_shared" } });
  assert.strictEqual(await t.box.pfvAddFolder("aws-ops", "/Users/me/notes"), "added");
  await t.pause();
  assert.deepStrictEqual(vmLines(t).map((l) => byCls(l, "vmrp-t")[0].textContent), ["/Users/me/notes is not shared with the box VM, so a box can’t read it."]);
});

test("a readable path with markup is drawn as text in the line", async () => {
  const bad = "/Users/me/<img src=x onerror=alert(1)>";
  const t = vmPage({ [bad]: { state: "not_shared" } }, {});
  t.box.docs["aws-ops"] = Object.assign({}, CLOUD_DOC, { context_paths: [bad] });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  await settle();
  assert.deepStrictEqual(vmLines(t).map((l) => byCls(l, "vmrp-t")[0].textContent), [bad + " is not shared with the box VM, so a box can’t read it."]);
  assert.strictEqual(t.els["pfv-in"].all((n) => n.tag === "img").length, 0);
});

test("the picker stays inside the page column: it hangs on its link's wrapper at no more than the width the form has", () => {
  const css = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ sel: m[1].trim(), body: m[2] }));
  const rule = (cls) => rules.filter((r) => new RegExp("\\." + cls + "(?![\\w-])").test(r.sel.split(/\s+/).pop()) && !r.sel.includes("@container"));
  const has = (cls, re) => rule(cls).some((r) => re.test(r.body));
  assert.ok(has("pfv-addwrap", /position:\s*relative/), "the wrapper is what the popover is placed against");
  assert.ok(has("pfv-pick", /position:\s*absolute/));
  assert.ok(has("pfv-pick", /max-width:\s*100%/), "420px at most, never wider than the form");
  assert.ok(has("pfv-pick", /width:\s*420px/));
  assert.ok(has("pfv-pick", /z-index:\s*30/), "over the blocks after it");
  assert.ok(has("pfv-pick-list", /max-height:/) && has("pfv-pick-list", /overflow-y:\s*auto/), "a long list scrolls under the filter instead of running down the page");
  assert.ok(has("pfv-pick-list", /min-height:\s*min\(var\(--pfv-pick-min/), "the list may not get shorter than it opened at, and never taller than the room");
  assert.ok(has("pfv-opt", /text-decoration:\s*none/), "primitives.css strikes every disabled button through; an Added option is not struck");
  assert.ok(has("pfv-opt-t", /overflow-wrap:\s*anywhere/) && has("pfv-opt-s", /overflow-wrap:\s*anywhere/), "a long name breaks rather than push the popover out");
  assert.ok(rules.some((r) => /\.pfv-opt\[hidden\]/.test(r.sel) && /display:\s*none/.test(r.body)), "a grid option is hidden by the filter");
  assert.ok(has("pfv-opt-t", /gap:\s*0 8px/), "the title's children keep an 8px gap");
  assert.ok(rules.some((r) => /\.pfv-opt-t\s*>\s*\.ui-icon$/.test(r.sel) && /margin-right:\s*-2px/.test(r.body)), "an item's own glyph sits 6px (8px gap less 2px) before its title");
  assert.ok(rules.some((r) => /\.pfv-pick-grp\[hidden\]/.test(r.sel) && /display:\s*none/.test(r.body)));
});

test("a relative folder shows the absolute-path error and blocks save", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  const input = () => field(t, "folder:1");
  assert.deepStrictEqual(texts(input().parent, "pfv-hint"), ["Read only. List a folder rather than a single file."]);
  typeInto(input(), "home/you/runbooks");
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.strictEqual(t.box.puts.length, 0, "nothing was sent");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["Use a full path that starts with /"]);
  assert.ok(input().className.includes("pfv-bad"));
  assert.strictEqual(input().value, "home/you/runbooks", "what was typed stays");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  typeInto(input(), "/home/you/runbooks");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), [], "the words go as soon as the field changes");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].context_paths, ["/home/you/other-repo/docs", "/home/you/runbooks"]);
});

test("a row that was added and not filled in is not sent, and removing it takes it outright", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  const folders = () => rowsOf(t, "access").filter((r) => texts(r, "pfv-k")[0] === "Folder");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  assert.strictEqual(folders().length, 2);
  byText(folders()[1], "button", "Remove")[0].click();
  assert.strictEqual(folders().length, 1, "a row never saved has nothing to undo");
  assert.ok(unsavedNote(t).hidden, "and nothing is pending");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].context_paths, ["/home/you/other-repo/docs"], "an empty folder row is dropped");
});

test("a domain is added as a row with the HTTPS-only hint and saves with the others", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Website").click();
  const input = field(t, "domain:2");
  assert.deepStrictEqual(texts(input.parent, "pfv-hint"), ["A website, e.g. api.example.com or *.example.com."], "one line (F12, spec §6 Websites)");
  assert.strictEqual(input.getAttribute("title"), "HTTPS only. IP addresses are not accepted.", "the rule moved to the field's title, nothing lost");
  typeInto(input, "*.example.net");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.com", "*.example.org", "*.example.net"]);
  assert.deepStrictEqual(t.box.puts[0].context_paths, ["/home/you/other-repo/docs"]);
  assert.deepStrictEqual(t.box.puts[0].github, CLOUD_DOC.github, "the cloud keys are untouched");
});

test("a refused domain says so in words under its row; a folder that is gone is under its own row", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Website").click();
  typeInto(field(t, "domain:2"), "10.0.0.1");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": egress_allow[2] "10.0.0.1": must be a normalised lowercase hostname (no trailing dot, no IP literal) or *.host', field: "egress_allow[2]" });
  await saveBlock(t, "access");
  const ferr = texts(blockOf(t, "access"), "pfv-ferr");
  assert.strictEqual(ferr.length, 1);
  assert.match(ferr[0], /^Not a valid website/);
  assert.ok(!/egress_allow|normalised/.test(ferr[0]), "no config keys");
  assert.ok(field(t, "domain:2").className.includes("pfv-bad"));
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": context_paths[0] "/home/you/other-repo/docs": does not exist', field: "context_paths[0]" });
  typeInto(field(t, "domain:2"), "ok.example.com");
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(rowFor(t, "access", "Folder", "/home/you/other-repo/docs"), "pfv-ferr"), ["This folder no longer exists. Remove it or pick another."]);
  byText(rowFor(t, "access", "Folder", "/home/you/other-repo/docs"), "button", "Remove")[0].click();
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), [], "removing the folder takes the refusal with it");
  t.box.putFail = null;
  assert.strictEqual(await saveBlock(t, "access"), true);
  const sent = t.box.puts[t.box.puts.length - 1];
  assert.ok(!("context_paths" in sent), "no readable folder is left");
  assert.deepStrictEqual(sent.egress_allow, ["api.example.com", "*.example.org", "ok.example.com"]);
});

test("the Access block in edit has no Files rows: what a private copy shares and the CLAUDE.md imports are More settings'", async () => {
  const t = cloudPage({ profiles: [PROFILES[0], cloudView({ clone_share: ["CLAUDE.md"] }), PROFILES[2], PROFILES[3]] });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.strictEqual(rowsOf(t, "access").filter((r) => texts(r, "pfv-k")[0] === "Files").length, 0);
  assert.deepStrictEqual(rowsOf(t, "access").map((r) => texts(r, "pfv-k")[0]).slice(-3), ["Folder", "Website", "Website"]);
  assert.ok(!/Set in Workspace|Set in Advanced/.test(blockOf(t, "access").textContent));
});

test("Access: the footer says what reaches running sessions, by what changed (#95)", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-fnote"), ["Saving gives the next session a new box. Running sessions keep theirs."]);
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Website").click();
  typeInto(field(t, "domain:2"), "new.example.com");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-fnote"), ["Running sessions follow this setting from their next connection. Saving gives the next session a new box."]);
  byText(rowFor(t, "access", "Folder", "/home/you/other-repo/docs"), "button", "Remove")[0].click();
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-fnote"),
    ["Running sessions get a website change at their next connection; a folder change reaches only new sessions. Saving gives the next session a new box."]);
});

test("GitHub: the owner row shows its fields and a Read only preset; untouched, no permissions are written", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.strictEqual(field(t, "gh:0:pick").value, "app:acme-app");
  assert.strictEqual(field(t, "gh:0:owner").value, "culiops");
  assert.strictEqual(field(t, "gh:0:repos").value, "payments-api");
  assert.deepStrictEqual(byCls(blockOf(t, "access"), "pfv-permsum").map((n) => n.textContent), ["Read only (6 of 7: actions, checks, contents, pull requests, issues, metadata)"]);
  assert.strictEqual(byText(blockOf(t, "access"), "button", "Customise").length, 1);
  assert.strictEqual(field(t, "gh:perm:contents"), undefined, "the seven are behind Customise");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  await saveBlock(t, "access");
  assert.ok(!("permissions" in t.box.puts[0].github), "the preset is the server's default: nothing is written");
});

test("GitHub customise sends only writable keys as write", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "Customise");
  for (const k of ["actions", "checks", "contents", "pull_requests", "issues", "metadata", "statuses"]) assert.ok(field(t, "gh:perm:" + k), k + " has a checkbox");
  assert.deepStrictEqual(["contents", "pull_requests", "issues"].map((k) => !!field(t, "gh:level:" + k)), [true, true, true], "read/write toggles on the three writable keys");
  for (const k of ["actions", "checks", "metadata", "statuses"]) assert.strictEqual(field(t, "gh:level:" + k), undefined, k + " can only be read");
  assert.strictEqual(field(t, "gh:perm:statuses").checked, false);
  tick(t, "gh:perm:statuses", true);
  setLevel(t, "gh:level:contents", "write");
  setLevel(t, "gh:level:issues", "write");
  assert.match(texts(blockOf(t, "access"), "pfv-warnw")[0], /^Write: this project works in your folder/);
  assert.match(byCls(blockOf(t, "access"), "pfv-permsum")[0].textContent, /^Can write: contents, issues\. Read only: /);
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].github.permissions, {
    actions: "read", checks: "read", contents: "write", pull_requests: "read", issues: "write", metadata: "read", statuses: "read",
  });
});

test("GitHub customise: unticking a write key and ticking it again gives read, and a custom set can be saved as ticked", async () => {
  const t = cloudPage({}, { github: { owners: [{ owner: "culiops", app: "acme-app", repos: ["payments-api"] }], permissions: { contents: "write", metadata: "read" } } });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "Customise");
  assert.strictEqual(field(t, "gh:perm:contents").checked, true);
  assert.strictEqual(field(t, "gh:level:contents").dataset.value, "write");
  assert.strictEqual(field(t, "gh:perm:actions").checked, false);
  tick(t, "gh:perm:contents", false);
  assert.strictEqual(field(t, "gh:level:contents"), undefined, "no level for a key that is off");
  tick(t, "gh:perm:contents", true);
  assert.strictEqual(field(t, "gh:level:contents").dataset.value, "read");
  setLevel(t, "gh:level:contents", "write");
  assert.ok(unsavedNote(t).hidden, "back to what was stored is no change");
  tick(t, "gh:perm:issues", true);
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].github.permissions, { contents: "write", issues: "read", metadata: "read" });
});

test("GitHub with no permission ticked is refused before the PUT, with the sentence under Permissions", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "Customise");
  for (const k of ["actions", "checks", "contents", "pull_requests", "issues", "metadata"]) tick(t, "gh:perm:" + k, false);
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.strictEqual(t.box.puts.length, 0);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["GitHub: tick at least one permission, or the agent gets none."]);
  tick(t, "gh:perm:contents", true);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), [], "the sentence goes when a box is ticked");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].github.permissions, { contents: "read" });
});

test("GitHub owner signing in with a token: not narrowed, no permissions to customise, stored permissions kept", async () => {
  const doc = { github: { owners: [{ owner: "culiops", token: "gh-pat", repos: ["payments-api"] }], permissions: { contents: "read" } } };
  const t = cloudPage({ profiles: [PROFILES[0], cloudView({ github_pat: true, github_permissions: { contents: "read" } }), PROFILES[2], PROFILES[3]] }, doc);
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.strictEqual(field(t, "gh:0:pick").value, "token:gh-pat");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-hint").filter((x) => /personal access token/.test(x)),
    ["A personal access token is not narrowed by CuliBox: it reaches whatever the token allows."]);
  assert.strictEqual(byText(blockOf(t, "access"), "button", "Customise").length, 0, "the server never applies the set to a token");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-permsum").length, 0);
  typeInto(field(t, "gh:0:repos"), "payments-api, runbooks");
  await saveBlock(t, "access");
  const g = t.box.puts[0].github;
  assert.deepStrictEqual(g.owners, [{ owner: "culiops", token: "gh-pat", repos: ["payments-api", "runbooks"] }], "a token owner carries no app key");
  assert.deepStrictEqual(g.permissions, { contents: "read" }, "what was stored is kept");
});

test("GitHub: switching the login between an App and a token shows or hides the permissions", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const sel = field(t, "gh:0:pick");
  assert.deepStrictEqual(sel.children.map((o) => o.value), ["app:acme-app", "token:gh-pat"]);
  assert.deepStrictEqual(sel.children.map((o) => o.textContent), ["acme-app · GitHub App, 1-hour tokens", "gh-pat · personal access token"]);
  sel.value = "token:gh-pat";
  sel.onchange();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-permsum").length, 0);
  assert.strictEqual(unsavedNote(t).hidden, false);
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].github.owners, [{ owner: "culiops", token: "gh-pat", repos: ["payments-api"] }]);
});

test("GitHub: a login the lists no longer have stays selectable, and the server's refusal goes under it in words", async () => {
  const t = cloudPage({ ghApps: [] }, { github: { owners: [{ owner: "culiops", app: "gone-app", repos: ["payments-api"] }] } });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.strictEqual(field(t, "gh:0:pick").value, "app:gone-app");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": github.owners[0].app "gone-app" is not defined in github_apps', field: "github.owners[0].app" });
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["Not found in Credentials. Remove it or create it."]);
  assert.ok(field(t, "gh:0:pick").className.includes("pfv-bad"));
});

test("a new GitHub owner needs a name, a repository and a login before anything is sent", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Another org or user").click();
  assert.strictEqual(field(t, "gh:1:pick").value, "app:acme-app", "the first login is preselected");
  assert.strictEqual(Node.focused, field(t, "gh:1:owner"));
  typeInto(field(t, "gh:1:repos"), "svc-a");
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["Name the GitHub org or user."]);
  typeInto(field(t, "gh:1:owner"), "acme-platform");
  typeInto(field(t, "gh:1:repos"), "");
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["List at least one repository."]);
  assert.strictEqual(t.box.puts.length, 0);
  typeInto(field(t, "gh:1:repos"), "svc-a, svc-b");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].github.owners, [
    { owner: "culiops", app: "acme-app", repos: ["payments-api"] },
    { owner: "acme-platform", app: "acme-app", repos: ["svc-a", "svc-b"] },
  ]);
  assert.deepStrictEqual(t.box.puts[0].github.egress_allow, ["extra.example.com"]);
});

test("a GitHub owner row left empty is dropped, as the old form did", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Another org or user").click();
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.strictEqual(t.box.puts[0].github.owners.length, 1);
});

test("a refusal that names a row (a token that is not defined any more) goes under that row in words", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": tokens[1] "sentry-staging" is not defined in static_tokens', field: "tokens[1]" });
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(rowFor(t, "access", "Token", "sentry-staging"), "pfv-ferr"), ["Not found in Credentials. Remove it or create it."]);
  assert.deepStrictEqual(texts(rowFor(t, "access", "Token", "grafana-prod"), "pfv-ferr"), []);
  assert.ok(!/static_tokens|tokens\[/.test(t.els["pfv-in"].textContent));
});

test("the picker's seam: pfvAddRow puts a named connection or token in as a pending row, once", async () => {
  const sandbox = { name: "sandbox", account_id: "333333333333", region: "eu-west-1" };
  const t = cloudPage({ awscEntries: [...page().box.awscEntries, sandbox] });
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "aws", name: "sandbox" }), false, "the block is not open yet");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "aws", name: "sandbox" }), true);
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "sandbox"), "pfv-rsub"), ["account 333333333333, eu-west-1"], "the row has the read view's words");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "aws", name: "sandbox" }), false, "it is there already");
  assert.strictEqual(unsavedNote(t).hidden, false);
  // A row that was removed comes back instead of being added twice.
  byText(rowFor(t, "access", "Token", "sentry-staging"), "button", "Remove")[0].click();
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "sentry-staging" }), true);
  assert.ok(!rowFor(t, "access", "Token", "sentry-staging").className.includes("pfv-removed"));
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["prod-read", "sandbox", "staging-read"]);
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod", "sentry-staging"]);
});

// A profile that stores no runtime runs in whatever the instance defaults to (the list view's runtime is that resolved tier), and the
// page shows it. Credentials, egress and readable folders need an EXPLICIT box on the server (internal/config/awsconn.go: "ValidateProfile
// sees only an explicit runtime"), so every save, whichever block it is, writes the tier the page shows (spec 9 rule 1; runtimeToSend).
const noTier = (t, name) => { delete t.box.docs[name].runtime; return t; };

test("a Cloud and tokens save on a profile that stores no runtime sends the tier the page shows, box", async () => {
  const t = noTier(cloudPage(), "aws-ops");
  await t.box.pfvShow("aws-ops");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Box · in place (automatic)", "the page reads the profile as boxed");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "gh-pat" }), true);
  await saveBlock(t, "access");
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].runtime, "box", "without it the server refuses the binding: credentials need an explicit box");
  assert.deepStrictEqual(t.box.puts[0].tokens, ["gh-pat", "grafana-prod", "sentry-staging"]);
  assert.strictEqual(t.box.asked.length, 0, "no host confirm: the tier did not change");
  assert.strictEqual(t.box.docs["aws-ops"].runtime, "box", "what the server keeps");
});

test("every block's save writes the tier the page shows, and keeps the keys no block owns", async () => {
  const save = {
    more: (t) => { edit(t, "more"); pickModel(t, "claude-sonnet-5"); return "more"; },
    token: (t) => { edit(t, "access"); t.box.pfvAddRow("access", { kind: "token", name: "gh-pat" }); return "access"; },
    domain: (t) => { edit(t, "access"); t.box.pfvAddRow("access", { kind: "domain" }); typeInto(field(t, "domain:2"), "extra.example.net"); return "access"; },
    login: (t) => { edit(t, "login"); const a = field(t, "account"); a.value = "work"; a.onchange(); return "login"; },
  };
  for (const id of Object.keys(save)) {
    const t = noTier(cloudPage(), "aws-ops");
    t.box.docs["aws-ops"].replyable = true;
    await t.box.pfvShow("aws-ops");
    await saveBlock(t, save[id](t));
    assert.strictEqual(t.box.puts[0].runtime, "box", id + " save");
    assert.strictEqual(t.box.puts[0].replyable, true, id + " save keeps a key no block of it owns");
    assert.deepStrictEqual(t.box.puts[0].github, CLOUD_DOC.github, id + " save keeps the GitHub binding");
  }
});

test("a profile that stores no runtime and resolves to host saves host, without the host confirm", async () => {
  // An instance whose default_runtime is host: the list view's runtime is host and so is the page.
  const t = page({ profiles: PROFILES.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { runtime: "host" }) : p)) });
  t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
  await t.box.pfvShow("infra-terraform");
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Host");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.strictEqual(t.box.puts[0].runtime, "host", "pinned to what the page showed, not handed back to the instance default");
  assert.strictEqual(t.box.asked.length, 0, "the tier did not change, so nothing to confirm");
});

test("with no box layer a runtime-less profile that holds nothing box-only stays blank (runtimeToSend); one that reads as host saves host", async () => {
  const box = page({ boxRuntime: "" });
  box.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" }; // names no tier, holds nothing a box alone accepts
  await box.box.pfvShow("infra-terraform");
  edit(box, "more");
  pickModel(box, "claude-sonnet-5");
  await saveBlock(box, "more");
  assert.ok(!("runtime" in box.box.puts[0]), "an Agent-only edit does not pin a tier the profile never named");
  const host = page({ boxRuntime: "", profiles: PROFILES.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { runtime: "host" }) : p)) });
  host.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
  await host.box.pfvShow("infra-terraform");
  edit(host, "more");
  pickModel(host, "claude-sonnet-5");
  await saveBlock(host, "more");
  assert.strictEqual(host.box.puts[0].runtime, "host");
});

// #164: with no box layer, a profile that stores no tier reads "In a box" only because a blank resolves to box. The server refuses a
// token, connection, GitHub binding or egress without an explicit box, and a readable folder or a private copy only works in a box,
// so the save names it when the profile being sent holds one of them, whichever block is saved.
test("with no box layer a runtime-less profile that holds credentials saves an explicit box, whichever block is saved", async () => {
  const save = {
    access: (t) => { edit(t, "access"); t.box.pfvAddRow("access", { kind: "token", name: "gh-pat" }); },
    more: (t) => { edit(t, "more"); pickModel(t, "claude-sonnet-5"); },
  };
  for (const id of Object.keys(save)) {
    const t = noTier(cloudPage({ boxRuntime: "" }), "aws-ops");
    await t.box.pfvShow("aws-ops");
    save[id](t);
    await saveBlock(t, id);
    assert.strictEqual(t.box.puts[0].runtime, "box", id + " save: a blank would be refused");
    assert.strictEqual(t.box.asked.length, 0, "no host confirm: the tier the page shows did not change");
  }
});

test("with no box layer, adding a token to a runtime-less profile that held nothing names box in the same save", async () => {
  const t = page({ boxRuntime: "" });
  t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "grafana-prod" }), true);
  await settle(); // the keep-hosts question (nothing to keep here) answers before a user could press Save
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod"]);
  assert.strictEqual(t.box.puts[0].runtime, "box");
});

// The Folder merge (it holds the tier) reads the whole profile, so it has to run after every other block's merge. The blocks are merged
// in the order they were opened, and a refused save opens a second block on top of the first (a repair block), so Folder can be opened
// before Access.
test("Folder opened before Access, or after it, still sees the token Access adds in the same save", async () => {
  for (const order of [["folder", "access"], ["access", "folder"]]) {
    const t = page({ boxRuntime: "" });
    t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
    await t.box.pfvShow("infra-terraform");
    clickBtn(blockOf(t, order[0]), "Edit");
    t.box.pfvOpenRepair(order[1]);
    t.box.pfvRender();
    assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), order);
    assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "grafana-prod" }), true);
    await settle(); // the keep-hosts question answers (nothing to keep) before Save is pressed
    await saveBlock(t, "folder");
    const what = "opened " + order.join(" then ");
    assert.strictEqual(t.box.puts.length, 1, what);
    assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod"], what);
    assert.strictEqual(t.box.puts[0].runtime, "box", what);
  }
});

test("Folder saved on its own, with Access open but unchanged, still names box for a profile that holds credentials", async () => {
  const t = noTier(cloudPage({ boxRuntime: "" }), "aws-ops");
  await t.box.pfvShow("aws-ops");
  edit(t, "folder");
  t.box.pfvOpenRepair("access");
  t.box.pfvRender();
  await saveBlock(t, "folder");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.strictEqual(t.box.asked.length, 0);
});

test("a stored tier is sent back as it is by every block's save", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  const h = page();
  await h.box.pfvShow("runbook-host");
  edit(h, "more");
  pickModel(h, "claude-sonnet-5");
  await saveBlock(h, "more");
  assert.strictEqual(h.box.puts[0].runtime, "host");
  assert.strictEqual(h.box.asked.length, 0);
});

// The tier the page shows, and so the tier every save writes, is the STORED profile's when it names one; only a profile that
// stores none takes the resolved tier (the list row: the instance's default). The list row can be stale (a failed list refetch
// after a save, a refetch that lands before the profile does), and a stale row must never write a tier: that would change
// where the profile runs with no host confirm (spec 9, C3; R40).
const rowTier = (name, runtime) => PROFILES.map((p) => (p.name === name ? Object.assign({}, p, { runtime }) : p));

test("a list row that says host over a stored box: the page reads box, and a Cloud or Agent save writes box with no confirm", async () => {
  const t = cloudPage({ profiles: [PROFILES[0], cloudView({ runtime: "host" }), PROFILES[2], PROFILES[3]] });
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Box · in place (automatic)");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "gh-pat" }), true);
  await saveBlock(t, "access");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.strictEqual(t.box.asked.length, 0);
  assert.strictEqual(t.box.docs["aws-ops"].runtime, "box", "the profile stays where it ran");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.strictEqual(t.box.puts[1].runtime, "box");
  assert.strictEqual(t.box.asked.length, 0);
  assert.strictEqual(t.box.docs["aws-ops"].runtime, "box");
});

test("a list row that says box over a stored host: the page reads On this machine, and a save writes host", async () => {
  const t = page({ profiles: rowTier("runbook-host", "box") });
  await t.box.pfvShow("runbook-host");
  assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Host");
  assert.ok(blockOf(t, "access"), "a host profile shows its Access block");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.strictEqual(t.box.puts[0].runtime, "host", "not turned into a box profile by a stale row");
  assert.strictEqual(t.box.asked.length, 0);
  assert.strictEqual(t.box.docs["runbook-host"].runtime, "host");
});

test("a profile that stores no runtime takes the resolved tier, from the list row", async () => {
  for (const [row, want] of [["host", "host"], ["box", "box"]]) {
    const t = page({ profiles: rowTier("infra-terraform", row) });
    t.box.docs["infra-terraform"] = { name: "infra-terraform", bin: "claude", rev: "r2" };
    await t.box.pfvShow("infra-terraform");
    assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], want === "host" ? "New session opens on: Host" : "New session opens on: Box · in place (automatic)");
    edit(t, "more");
    pickModel(t, "claude-sonnet-5");
    await saveBlock(t, "more");
    assert.strictEqual(t.box.puts[0].runtime, want, "row " + row);
    assert.strictEqual(t.box.asked.length, 0);
  }
});

test("after a host switch whose list refetch gave back the old row, the page reads host and the next save keeps host", async () => {
  // The harness's loadProfiles leaves the list as it was: the row still says box after the switch (review B M11).
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "folder");
  segBtn(t, "host").click();
  await clickBtn(blockOf(t, "folder"), "Save as host…");
  await settle();
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.strictEqual(t.box.asked.length, 1, "the switch asked once");
  assert.strictEqual(t.box.profiles.find((p) => p.name === "aws-ops").runtime, "box", "the list row is stale");
  assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Host", "the page reads the stored tier");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.strictEqual(t.box.puts[1].runtime, "host");
  assert.strictEqual(t.box.asked.length, 1, "no second question, and no quiet change back to box");
  assert.strictEqual(t.box.docs["aws-ops"].runtime, "host");
});

test("Duplicate offers the stored tier of the source, not a stale row's", async () => {
  const t = cloudPage({ profiles: [PROFILES[0], cloudView({ runtime: "host" }), PROFILES[2], PROFILES[3]] });
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  assert.strictEqual(field(t, "tier-box").checked, true);
  assert.strictEqual(field(t, "tier-host").checked, false);
});

// The old-style AWS setting: the server's convert, today's confirm and write acknowledgement.
const legacyPage = () => cloudPage(
  { profiles: [PROFILES[0], cloudView({ aws_connections: undefined, aws_inline: { name: "legacy-prod", prod: true, elevate_max_minutes: 30 } }), PROFILES[2], PROFILES[3]] },
  { aws_connections: undefined, aws: { source_profile: "old", role_arn: "arn:aws:iam::123456789012:role/ops", region: "eu-west-1", label: "legacy-prod" } },
);
const convertCalls = (t) => t.calls.filter((c) => /convert-aws/.test(c));

test("the old-style AWS row offers Move to a saved connection, which asks and converts on the server", async () => {
  const t = legacyPage();
  const posts = [];
  const real = t.box.api;
  t.box.api = async (p, o) => {
    if (/convert-aws$/.test(p)) { posts.push(JSON.parse(o.body)); t.calls.push("POST " + p); return { connection: "aws-ops" }; }
    return real(p, o);
  };
  await t.box.pfvShow("aws-ops");
  const row = readLine(t, "Old-style AWS setting");
  assert.deepStrictEqual(texts(row, "pfv-tag"), ["PROD"]);
  assert.ok(row.textContent.startsWith("Old-style AWS setting (legacy-prod) PROD · "), "the binding's own label is said");
  await byText(row, "button", "Move to a saved connection")[0].click();
  assert.ok(t.calls.includes("confirm:Move to a saved connection:"));
  assert.deepStrictEqual(posts, [{}]);
  assert.ok(t.calls.includes("refreshCredLists"), "the new connection is listed before the profile is drawn");
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-warn"), ["Converted to the connection aws-ops. The project now uses it; the next session gets a new box."]);
});

test("a convert that needs the write acknowledgement asks again, then sends it", async () => {
  const t = legacyPage();
  const posts = [];
  const real = t.box.api;
  t.box.api = async (p, o) => {
    if (!/convert-aws$/.test(p)) return real(p, o);
    const body = JSON.parse(o.body);
    posts.push(body);
    if (!body.ack_write) throw apiErr(409, { error: "the role can write", code: "needs_ack", verdict: { actions: ["s3:PutObject"] } });
    return { connection: "aws-ops" };
  };
  await t.box.pfvShow("aws-ops");
  await byText(readLine(t, "Old-style AWS setting"), "button", "Move to a saved connection")[0].click();
  assert.deepStrictEqual(posts, [{}, { ack_write: true }]);
  assert.strictEqual(t.calls.filter((c) => c.startsWith("confirm:")).length, 2);
});

test("a declined convert, a refusal and unsaved changes each leave the profile as it was", async () => {
  const t = legacyPage();
  const real = t.box.api;
  t.box.api = async (p, o) => { if (/convert-aws$/.test(p)) { t.calls.push("POST " + p); throw apiErr(400, { error: "no role to convert" }); } return real(p, o); };
  await t.box.pfvShow("aws-ops");
  const link = () => byText(readLine(t, "Old-style AWS setting"), "button", "Move to a saved connection")[0];
  t.box.confirmAnswer = false;
  await link().click();
  assert.deepStrictEqual(convertCalls(t), [], "declined: nothing is sent");
  t.box.confirmAnswer = true;
  await link().click();
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-err"), ["aws: no role to convert"], "a refusal reads as the Credentials screen words it");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  const before = convertCalls(t).length;
  await link().click();
  assert.strictEqual(convertCalls(t).length, before, "unsaved changes would be lost by the convert: it is refused");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-nudge"), ["Save or discard these changes first"]);
});

test("the old-style AWS row can be removed in the form, and the save drops the setting", async () => {
  const t = legacyPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const row = () => rowFor(t, "access", "AWS", "Old-style AWS setting");
  assert.strictEqual(byText(row(), "button", "Move to a saved connection").length, 1, "the form offers the move too");
  byText(row(), "button", "Remove")[0].click();
  assert.ok(row().className.includes("pfv-removed"));
  assert.strictEqual(unsavedNote(t).hidden, false);
  await saveBlock(t, "access");
  assert.ok(!("aws" in t.box.puts[0]));
  const again = legacyPage();
  await again.box.pfvShow("aws-ops");
  edit(again, "access");
  await saveBlock(again, "access");
  assert.ok("aws" in again.box.puts[0], "an old-style setting that is not removed goes back as stored");
});

test("a missing credential stays red while its removal is pending: no rule that is about a removed row sets the colour of .pfv-miss", () => {
  const css = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((m) => ({ sel: m[1].trim(), body: m[2] }));
  const sets = (r, prop) => new RegExp("(?:^|[;\\s])" + prop + "\\s*:").test(r.body);
  const miss = rules.filter((r) => /\.pfv-miss(?![\w-])/.test(r.sel));
  assert.ok(miss.some((r) => !/\.pfv-removed/.test(r.sel) && /color:\s*var\(--red\)/.test(r.body)), "Not found in Credentials is red (the founder's decision)");
  // The strike shows the removal is pending; the colour stays. A rule may strike it, none may recolour it.
  const recolour = miss.filter((r) => /\.pfv-removed/.test(r.sel) && sets(r, "color"));
  assert.deepStrictEqual(recolour.map((r) => r.sel), [], "a pending removal must not mute the red text");
  assert.ok(miss.some((r) => /\.pfv-removed/.test(r.sel) && /line-through/.test(r.body)), "and it is struck through like the rest of the row");
});

// The server counts `aws_connections[i]` in the list the failing PUT carried: the stored one when another block saved, the one
// the Cloud merge builds (sorted) when Cloud was part of the save. A stored list nobody sorted tells the two apart.
const unsortedPage = (lists) => cloudPage(
  { profiles: [PROFILES[0], cloudView(lists), PROFILES[2], PROFILES[3]] }, lists,
);
const undefinedRef = (field, name, table) => apiErr(400, { error: 'profile "aws-ops": ' + field + " " + JSON.stringify(name) + " is not defined in " + table, field });

test("a refusal from another block's save lands under the row the server counted: the stored order, not the sorted one", async () => {
  for (const [key, kind, table, first, second] of [["aws_connections", "AWS", "aws_connections", "staging-read", "prod-read"], ["tokens", "Token", "static_tokens", "sentry-staging", "grafana-prod"]]) {
    const t = unsortedPage({ [key]: [first, second] });
    await t.box.pfvShow("aws-ops");
    edit(t, "more");
    pickModel(t, "claude-sonnet-5");
    t.box.putFail = undefinedRef(key + "[0]", first, table);
    await saveBlock(t, "more");
    assert.deepStrictEqual(t.box.puts[0][key], [first, second], "the agent's save carried the stored order");
    assert.deepStrictEqual(Object.keys(t.run("pfvState").edits).sort(), ["access", "more"]);
    assert.deepStrictEqual(texts(rowFor(t, "access", kind, first), "pfv-ferr"), ["Not found in Credentials. Remove it or create it."], key + ": the blamed row");
    assert.deepStrictEqual(texts(rowFor(t, "access", kind, second), "pfv-ferr"), [], key + ": a good credential is not blamed");
  }
});

test("a refusal from another block's save names a folder or a domain by its place in the stored list", async () => {
  const folders = ["/home/you/a", "/home/you/b", "/home/you/c"];
  const t = unsortedPage({ context_paths: folders, egress_allow: ["x.example.com", "y.example.com"] });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": context_paths[1] "/home/you/b": does not exist', field: "context_paths[1]" });
  await saveBlock(t, "more");
  const folderErrs = folders.map((p) => texts(rowFor(t, "access", "Folder", p), "pfv-ferr"));
  assert.deepStrictEqual(folderErrs, [[], ["This folder no longer exists. Remove it or pick another."], []]);
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": egress_allow[1] "y.example.com": must be a normalised lowercase hostname (no trailing dot, no IP literal) or *.host', field: "egress_allow[1]" });
  await saveBlock(t, "more");
  assert.deepStrictEqual(["x.example.com", "y.example.com"].map((h) => texts(rowFor(t, "access", "Website", h), "pfv-ferr").length), [0, 1]);
});

test("a refusal from Cloud's own save lands under the row of the sorted list it sent", async () => {
  const t = unsortedPage({ aws_connections: ["staging-read", "prod-read"] });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  t.box.putFail = undefinedRef("aws_connections[0]", "prod-read", "aws_connections");
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["prod-read", "staging-read"], "Cloud sends its list sorted");
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "prod-read"), "pfv-ferr"), ["Not found in Credentials. Remove it or create it."]);
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "staging-read"), "pfv-ferr"), []);
});

test("an unrelated block's save refused for a credential opens Cloud with the error under that row; Remove and Save send one PUT with both changes", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = undefinedRef("aws_connections[1]", "staging-read", "aws_connections");
  assert.strictEqual(await saveBlock(t, "more"), false);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits).sort(), ["access", "more"], "the one-open-block rule yields to repair");
  assert.deepStrictEqual(texts(rowFor(t, "access", "AWS", "staging-read"), "pfv-ferr"), ["Not found in Credentials. Remove it or create it."]);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), ["Not saved: an AWS connection in Access needs a fix first. Show"]);
  assert.ok(!/aws_connections/.test(t.els["pfv-in"].textContent), "no config keys on the page");
  t.box.putFail = null;
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.strictEqual(t.box.puts.length, 2, "the refused PUT and one that went through");
  assert.deepStrictEqual(t.box.puts[1].aws_connections, ["prod-read"]);
  assert.strictEqual(t.box.puts[1].options.model, "claude-sonnet-5", "the Agent change went in the same PUT");
  assert.deepStrictEqual(t.box.puts[1].tokens, ["grafana-prod", "sentry-staging"]);
  assert.strictEqual(Object.keys(t.run("pfvState").edits).length, 0);
});

test("Discard after several removes and adds sends nothing and leaves the profile as stored", async () => {
  const sandbox = { name: "sandbox", account_id: "333333333333", region: "eu-west-1" };
  const t = cloudPage({ awscEntries: [...page().box.awscEntries, sandbox] });
  await t.box.pfvShow("aws-ops");
  const before = rowsOf(t, "access").map((r) => r.textContent);
  const stored = JSON.stringify(t.run("pfvState").doc);
  edit(t, "access");
  for (const [kind, name] of [["AWS", "staging-read"], ["Token", "grafana-prod"], ["GitHub", "culiops"]]) byText(rowFor(t, "access", kind, name), "button", "Remove")[0].click();
  t.box.pfvAddRow("access", { kind: "aws", name: "sandbox" });
  t.box.pfvAddRow("access", { kind: "github" });
  typeInto(field(t, "gh:1:owner"), "acme-platform");
  assert.strictEqual(unsavedNote(t).hidden, false);
  assert.strictEqual(t.run("pfvState").pending, true);
  clickBtn(blockOf(t, "access"), "Discard");
  assert.strictEqual(t.box.puts.length, 0, "nothing was sent");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  assert.deepStrictEqual(rowsOf(t, "access").map((r) => r.textContent), before, "the read view is as it was");
  assert.strictEqual(JSON.stringify(t.run("pfvState").doc), stored, "so is the stored profile");
  assert.ok(unsavedNote(t).hidden);
  assert.strictEqual(t.run("pfvState").pending, false);
  // Opened again, the form starts from what is stored: nothing struck, nothing added.
  edit(t, "access");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-removed").length, 0);
  assert.deepStrictEqual(rowsOf(t, "access").map((r) => texts(r, "pfv-k")[0]), ["AWS", "AWS", "GitHub", "Token", "Token", "Folder", "Website", "Website"], "the cloud rows, then the folders and domains");
  assert.ok(unsavedNote(t).hidden);
});

test("every top-level name in pfv-cloud.js is unique across the page scripts", () => {
  const names = (src) => new Set([...src.matchAll(/^(?:async\s+)?(?:function\s+|const\s+|let\s+|var\s+)([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]));
  const mine = names(fs.readFileSync(path.join(STATIC, "pfv-cloud.js"), "utf8"));
  assert.ok(mine.size > 10);
  // pfc/PFC_ for its own; the pfv names are the page's seams for the pages that call into it.
  const seams = new Set(["pfvOpenPicker", "pfvClosePicker", "pfvAddRow", "pfvConvertAws"]);
  assert.ok([...mine].every((n) => /^(pfc|PFC_)/.test(n) || seams.has(n)), "every name is pfc/PFC_ prefixed or a seam: " + [...mine].join(", "));
  const clashes = [];
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js") && x !== "pfv-cloud.js")) {
    for (const n of names(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (mine.has(n)) clashes.push(n + " (" + f + ")");
  }
  assert.deepStrictEqual(clashes, []);
});

test("Cloud and tokens and Also reachable register their editors through the seam", () => {
  const t = page();
  for (const id of ["access", "access"]) {
    assert.ok(t.run("PFV_EDITORS")[id], id + " registered itself");
    assert.throws(() => t.box.pfvRegisterEditor(id, {}), new RegExp("registered twice: " + id));
  }
});

// --- Advanced (spec 5.3, 5.5; pfv-advanced.js) -----------------------------------------------------------------------------

const ENVROWS = require("../static/envrows.js");
const advOf = (t) => blockOf(t, "more");
const WITH_STORE = { secretSources: [{ type: "store" }] };
// "+ Add secret" is a menu: the old direct click is its By name item (offered once a secret source is configured).
const addByName = (t) => { clickBtn(advOf(t), "+ Add secret"); optBtn(t, "more", "By name (older form)").click(); };
// advSec: the Advanced part of More settings in edit (its own heading), where the Advanced controls are.
const advSec = (t) => byCls(advOf(t), "pfv-msec").find((s) => texts(s, "pfv-msec-h")[0] === "Advanced");
const advLabels = (t) => texts(advSec(t), "pfv-flabel");
// The refusals the user can see: a field's line is hidden, not removed, once its words are stale.
const advErrs = (t) => byCls(advOf(t), "pfv-ferr").filter((n) => !n.hidden).map((n) => n.textContent);
const openAdv = async (t, name, doc) => {
  if (doc) t.box.docs[name] = Object.assign({}, DOCS[name], doc);
  await t.box.pfvShow(name);
  edit(t, "more");
  return advOf(t);
};
const typeArgs = (t, text) => { const a = field(t, "args"); a.value = text; a.oninput(); };
const advTick = (t, key, on) => { const c = field(t, key); c.checked = on; c.onchange(); };
// The variables and secrets: rows of the page's grammar (a kind column, the content, Remove or Undo).
const envRowsOf = (t) => byCls(advOf(t), "pfv-row");
const rowInputs = (row) => row.all((n) => n.tag === "input");
const rowName = (row) => rowInputs(row)[0];
const rowRm = (row) => byCls(row, "pfv-rmbtn")[0];
const typeRow = (row, name, value) => {
  const k = rowName(row);
  k.value = name; k.oninput();
  if (value !== undefined) { const v = rowInputs(row)[1]; v.value = value; v.oninput(); }
};
const unsaved = (t) => !byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden;

test("More settings lists what Advanced holds, and the form opened from Edit holds it", async () => {
  // Nothing set: the one row says so, and the Edit button opens the form all the same.
  const t = page();
  await t.box.pfvShow("aws-ops");
  clickBtn(advOf(t), "Show");
  const envRow = (x) => byCls(advOf(x), "pfv-arow").filter((r) => ["Environment and args", "Arguments", "Environment"].includes(texts(r, "pfv-ak")[0])).map((r) => r.textContent);
  assert.deepStrictEqual(envRow(t), ["Environment and argsnone set"]);
  // Something set: listed, and the form opened from the Edit button holds it.
  const set = page();
  set.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { args: ["--verbose"], env: { LOG_LEVEL: "debug" } });
  await set.box.pfvShow("aws-ops");
  clickBtn(advOf(set), "Show");
  assert.deepStrictEqual(envRow(set), ["Arguments--verbose", "EnvironmentLOG_LEVEL"]);
  edit(set, "more");
  assert.ok(advOf(set).className.includes("pfv-editing"));
  assert.strictEqual(field(set, "args").value, "--verbose");
  assert.deepStrictEqual(envRowsOf(set).map((r) => [rowInputs(r)[0].value, rowInputs(r)[1].value]), [["LOG_LEVEL", "debug"]]);
  // The first setting saved from "none set" is listed at once.
  edit(t, "more");
  typeArgs(t, "--verbose");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.deepStrictEqual(envRow(t), ["Arguments--verbose"], "More settings stays shown after the save");
  assert.deepStrictEqual(t.box.puts[0].args, ["--verbose"]);
});

test("base: a box profile shows the one it has and a save keeps it; a host profile offers it in the mockup's words, the default stored as none", async () => {
  const t = page();
  await openAdv(t, "aws-ops", { base: "clean" });
  assert.strictEqual(field(t, "base").value, "clean");
  typeArgs(t, "--verbose");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.strictEqual(t.box.puts[0].base, "clean", "a save from a box profile keeps the base the profile has");
  assert.deepStrictEqual(t.box.puts[0].args, ["--verbose"]);
  // A host profile does offer it, in the mockup's words; the default is stored as no base.
  const h = page();
  await openAdv(h, "runbook-host", { base: "clean" });
  assert.deepStrictEqual(Array.from(field(h, "base").children).map((o) => o.textContent), ["Everything you have (inherit)", "Minimal, no secrets (clean)", "Your login shell (login)"]);
  assert.strictEqual(field(h, "base").value, "clean");
  field(h, "base").value = "inherit"; field(h, "base").onchange();
  assert.strictEqual(await clickBtn(advOf(h), "Save"), true);
  assert.ok(!("base" in h.box.puts[0]), "inherit is the default: no base is stored");
  const login = page();
  await openAdv(login, "runbook-host");
  field(login, "base").value = "login"; field(login, "base").onchange();
  await clickBtn(advOf(login), "Save");
  assert.strictEqual(login.box.puts[0].base, "login");
});

test("env row errors block save", async () => {
  const t = page(WITH_STORE);
  await openAdv(t, "aws-ops");
  clickBtn(advOf(t), "+ Add variable");
  assert.strictEqual(envRowsOf(t).length, 1);
  assert.strictEqual(Node.focused, rowName(envRowsOf(t)[0]), "focus goes to the new row's name");
  typeRow(envRowsOf(t)[0], "1BAD", "x");
  const want = ENVROWS.rowError([{ key: "1BAD", value: "x", kind: "literal" }]);
  assert.ok(want.length > 0);
  assert.strictEqual(await clickBtn(advOf(t), "Save"), false);
  assert.strictEqual(t.box.puts.length, 0, "nothing is sent");
  assert.deepStrictEqual(advErrs(t), [want], "the sentence is under the variables, inside the block");
  assert.deepStrictEqual(texts(advOf(t), "pfv-st-invalid"), ["One field needs a fix before this can save."]);
  assert.strictEqual(envRowsOf(t).length, 1, "what was typed is still there");
  assert.strictEqual(rowName(envRowsOf(t)[0]).value, "1BAD");
  // Fixing the name takes the sentence away, and the same Save goes through.
  typeRow(envRowsOf(t)[0], "LEVEL");
  assert.deepStrictEqual(advErrs(t), [], "the refusal goes when the rows change");
  // A name listed twice is refused too, literal against secret as the server does.
  addByName(t);
  typeRow(envRowsOf(t)[1], "LEVEL");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), false);
  assert.deepStrictEqual(advErrs(t), ['Listed twice: "LEVEL".']);
  assert.strictEqual(t.box.puts.length, 0);
  typeRow(envRowsOf(t)[1], "LEVEL_FROM_STORE");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].env, { LEVEL: "x" });
  assert.deepStrictEqual(t.box.puts[0].secrets, ["LEVEL_FROM_STORE"]);
  // Only the rows that stay are checked: a stored row whose name was broken blocks Save while it is there, and not once it is pending removal.
  const g = page();
  await openAdv(g, "aws-ops", { env: { OLD: "1", KEEP: "2" } });
  typeRow(envRowsOf(g)[0], "1BAD");
  assert.strictEqual(await clickBtn(advOf(g), "Save"), false);
  assert.deepStrictEqual(advErrs(g), [ENVROWS.rowError([{ key: "1BAD", value: "1", kind: "literal" }])]);
  rowRm(envRowsOf(g)[0]).click();
  assert.deepStrictEqual(advErrs(g), [], "the refusal was about a row that is going");
  assert.strictEqual(await clickBtn(advOf(g), "Save"), true);
  assert.deepStrictEqual(g.box.puts[0].env, { KEEP: "2" });
  // A name listed twice counts only among the rows that stay: remove A, add A again.
  const d = page();
  await openAdv(d, "aws-ops", { env: { A: "1" } });
  rowRm(envRowsOf(d)[0]).click();
  clickBtn(advOf(d), "+ Add variable");
  typeRow(envRowsOf(d)[1], "A", "2");
  assert.strictEqual(await clickBtn(advOf(d), "Save"), true);
  assert.deepStrictEqual(d.box.puts[0].env, { A: "2" });
});

test("removing an env row is pending until save and undo restores it", async () => {
  const t = page(WITH_STORE);
  await openAdv(t, "aws-ops", { env: { KEEP: "1", DROP: "2" }, secrets: ["TOKEN_NAME"] });
  // The mockup's rows: the kind, then a name and a value (a secret: a name and where it is read from), then Remove.
  const rows = envRowsOf(t);
  assert.deepStrictEqual(rows.map((r) => texts(r, "pfv-k")[0]), ["Variable", "Variable", "Secret"]);
  assert.deepStrictEqual(rowInputs(rows[0]).map((i) => [i.getAttribute("aria-label"), i.getAttribute("placeholder"), i.value]), [["Variable name", "NAME", "KEEP"], ["Value", "value", "1"]]);
  assert.deepStrictEqual(rowInputs(rows[2]).map((i) => [i.getAttribute("aria-label"), i.getAttribute("placeholder"), i.value]), [["Secret name", "NAME", "TOKEN_NAME"]]);
  assert.deepStrictEqual(texts(rows[2], "pfv-hint"), ["Resolved at start from the credential store."]);
  assert.deepStrictEqual(rows.map((r) => rowRm(r).textContent), ["Remove", "Remove", "Remove"]);
  assert.ok(rows.every((r) => !r.className.includes("pfv-removed")) && !unsaved(t));
  // Edit the value, then Remove: the row stays, struck through, with Undo; the form holds a change; nothing is sent.
  rowInputs(rows[1])[1].value = "3"; rowInputs(rows[1])[1].oninput();
  rowRm(rows[1]).click();
  let now = envRowsOf(t);
  assert.strictEqual(now.length, 3, "the row is still listed");
  assert.ok(now[1].className.includes("pfv-removed"));
  assert.strictEqual(rowInputs(now[1]).length, 0, "its words, not inputs");
  assert.deepStrictEqual(texts(now[1], "pfv-mono"), ["DROP", "3"]);
  assert.strictEqual(rowRm(now[1]).textContent, "Undo");
  assert.strictEqual(rowRm(now[1]).getAttribute("aria-label"), "Undo removing variable DROP");
  assert.strictEqual(Node.focused, rowRm(now[1]), "focus stays on the button");
  assert.ok(unsaved(t));
  assert.strictEqual(t.box.puts.length, 0);
  // Undo: the row is back as it was left, typed value included.
  rowRm(now[1]).click();
  now = envRowsOf(t);
  assert.ok(!now[1].className.includes("pfv-removed"));
  assert.deepStrictEqual(rowInputs(now[1]).map((i) => i.value), ["DROP", "3"]);
  assert.strictEqual(rowRm(now[1]).textContent, "Remove");
  rowInputs(now[1])[1].value = "2"; rowInputs(now[1])[1].oninput();
  assert.ok(!unsaved(t), "removed and brought back, value put back: no change");
  // A row added in this edit and then removed just disappears.
  clickBtn(advOf(t), "+ Add variable");
  assert.strictEqual(envRowsOf(t).length, 4);
  rowRm(envRowsOf(t)[3]).click();
  assert.strictEqual(envRowsOf(t).length, 3);
  assert.ok(envRowsOf(t).every((r) => !r.className.includes("pfv-removed")));
  assert.ok(!unsaved(t));
  // Removed and saved: the row is not sent, the others are.
  rowRm(envRowsOf(t)[1]).click();
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].env, { KEEP: "1" });
  assert.deepStrictEqual(t.box.puts[0].secrets, ["TOKEN_NAME"]);
  // The last row removed: it is still listed, struck, until Save; then env is gone.
  const e = page();
  await openAdv(e, "aws-ops", { env: { ONE: "1" } });
  rowRm(envRowsOf(e)[0]).click();
  assert.strictEqual(envRowsOf(e).length, 1);
  assert.deepStrictEqual(texts(advOf(e), "pfv-hint").filter((x) => /^None/.test(x)), [], "the empty line waits for the save");
  await clickBtn(advOf(e), "Save");
  assert.ok(!("env" in e.box.puts[0]));
});

test("a removed secret is not sent", async () => {
  const t = page();
  await openAdv(t, "aws-ops", { secrets: ["A_SECRET", "B_SECRET"], env: { KEEP: "1" } });
  const secrets = () => envRowsOf(t).filter((r) => texts(r, "pfv-k")[0] === "Secret");
  rowRm(secrets()[0]).click();
  assert.ok(secrets()[0].className.includes("pfv-removed"));
  assert.deepStrictEqual(texts(secrets()[0], "pfv-mono"), ["A_SECRET"], "a secret has only its name to strike");
  assert.deepStrictEqual(texts(secrets()[0], "pfv-hint"), [], "and no line about where it is read from");
  assert.strictEqual(rowRm(secrets()[0]).getAttribute("aria-label"), "Undo removing secret A_SECRET");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].secrets, ["B_SECRET"]);
  assert.deepStrictEqual(t.box.puts[0].env, { KEEP: "1" });
  // Every secret removed: the key goes.
  const u = page();
  await openAdv(u, "aws-ops", { secrets: ["ONLY"] });
  rowRm(envRowsOf(u)[0]).click();
  await clickBtn(advOf(u), "Save");
  assert.ok(!("secrets" in u.box.puts[0]));
});

test("imports row hidden when bundling is off keeps imports_off", async () => {
  const t = page({ bundleImports: false });
  await openAdv(t, "aws-ops", { imports_off: true });
  assert.strictEqual(field(t, "imports_off"), undefined, "the row is not drawn");
  assert.ok(!/CLAUDE\.md/.test(advOf(t).textContent), "and not explained in words nobody asked for");
  typeArgs(t, "--verbose");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.strictEqual(t.box.puts[0].imports_off, true, "the stored value goes back as it was");
  // Before /api/meta has answered nothing is known: the row stays. Once it has, a bundling instance shows it too.
  const early = page({ metaLoaded: false, bundleImports: false });
  await openAdv(early, "aws-ops");
  assert.ok(field(early, "imports_off"), "the row is there until /api/meta says bundling is off");
  const on = page();
  await openAdv(on, "aws-ops", { imports_off: true });
  assert.strictEqual(field(on, "imports_off").checked, false, "off is unchecked");
  advTick(on, "imports_off", true);
  assert.strictEqual(await clickBtn(advOf(on), "Save"), true);
  assert.ok(!("imports_off" in on.box.puts[0]), "checked is the default: nothing stored");
  // A row that stops being usable while the form is open has no say any more: what was ticked in it is not sent.
  const late = page();
  await openAdv(late, "aws-ops");
  advTick(late, "imports_off", false);
  late.box.bundleImports = false;
  assert.strictEqual(await clickBtn(advOf(late), "Save"), true);
  assert.ok(!("imports_off" in late.box.puts[0]), "the stored value, which was none");
  // A host profile keeps the row for the box: shown while there is a box layer, and with bundling off it goes like any other.
  const host = page();
  await openAdv(host, "runbook-host", { imports_off: true });
  assert.ok(field(host, "imports_off"));
  const hostOff = page({ bundleImports: false });
  await openAdv(hostOff, "runbook-host", { imports_off: true });
  assert.strictEqual(field(hostOff, "imports_off"), undefined);
  const hostNoBox = page({ boxRuntime: "" });
  await openAdv(hostNoBox, "runbook-host", { imports_off: true });
  assert.strictEqual(field(hostNoBox, "imports_off"), undefined, "no box layer, nothing to give");
  // An account with no personal config says so in the row's own words.
  const acct = page({ accountsCache: [{ name: "work" }] });
  await openAdv(acct, "aws-ops", { account: "work", imports_off: true });
  assert.strictEqual(field(acct, "imports_off"), undefined);
  assert.deepStrictEqual(texts(advOf(acct), "pfv-hint").filter((x) => /personal config/.test(x)), ["This account does not use your personal config, so its boxes get no CLAUDE.md imports."]);
  typeArgs(acct, "--x");
  await clickBtn(advOf(acct), "Save");
  assert.strictEqual(acct.box.puts[0].imports_off, true);
});

test("Advanced edit form: the mockup's fields in order, for a box profile and for a host profile; no Applies tag", async () => {
  const t = page({ repliesEnabled: true });
  await openAdv(t, "aws-ops");
  assert.deepStrictEqual(advLabels(t), ["Environment it starts with", "Extra command-line arguments", "Environment variables"]);
  assert.deepStrictEqual(texts(advSec(t), "pfv-check-t"), ["Bypass permissions", "Answer prompts from the sidebarSets the default in New session.", "Include files my CLAUDE.md pulls in with @Read-only copies in the box."]);
  assert.strictEqual(field(t, "args").getAttribute("placeholder"), "--some-flag");
  const inheritLine = t.run("PFA_BASE_LINES").inherit + t.run("PFA_INHERIT_CLAUDE");
  const envLine = t.run("PFA_ENV_HINT");
  assert.deepStrictEqual(texts(advSec(t), "pfv-hint"), [inheritLine, "One per line.", "None. The agent gets the box's minimal environment.", envLine]);
  assert.strictEqual(byText(advOf(t), "button", "+ Add variable").length + byText(advOf(t), "button", "+ Add secret").length, 2);
  assert.strictEqual(Node.focused, field(t, "bin"), "focus goes to the block's first control, the command");
  const h = page({ repliesEnabled: true });
  await openAdv(h, "runbook-host");
  assert.deepStrictEqual(advLabels(h), ["Environment it starts with", "Extra command-line arguments", "Environment variables"]);
  assert.deepStrictEqual(texts(advSec(h), "pfv-check-t"), ["Bypass permissions", "Answer prompts from the sidebarSets the default in New session.", "Include files my CLAUDE.md pulls in with @Read-only copies in the box."]);
  assert.deepStrictEqual(texts(advSec(h), "pfv-hint"), [inheritLine, "One per line.", "None added on top of the starting environment.", envLine]);
  assert.ok(advOf(h).className.includes("pfv-editing"));
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-applies").length + byCls(h.els["pfv-in"], "pfv-applies").length, 0);
  // Opened and not touched holds no change; model and effort are the Agent part's, not Advanced's.
  assert.ok(byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden);
  assert.ok(field(t, "options.model") && !advSec(t).contains(field(t, "options.model")));
});

test("Advanced on a box profile draws Environment it starts with, with no Applies tag", async () => {
  const t = page();
  await openAdv(t, "aws-ops");
  const base = field(t, "base");
  assert.ok(base, "the base select is drawn on a box profile");
  const label = byCls(base.parent, "pfv-flabel")[0];
  assert.strictEqual(label.textContent, "Environment it starts with");
  assert.strictEqual(byCls(label, "pfv-applies").length, 0);
  assert.ok(!texts(advOf(t), "pfv-hint").includes("Environment it starts with only applies on this machine; a box always starts minimal."));
});

test("an Advanced save keeps base on a box profile and writes the one picked", async () => {
  const t = page();
  await openAdv(t, "aws-ops", { base: "login" });
  assert.strictEqual(field(t, "base").value, "login");
  typeArgs(t, "--x");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.strictEqual(t.box.puts[0].base, "login", "the base stored while it was a host profile stays");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  const u = page();
  await openAdv(u, "aws-ops", { base: "login" });
  const sel = field(u, "base");
  sel.value = "clean";
  sel.onchange();
  assert.strictEqual(await clickBtn(advOf(u), "Save"), true);
  assert.strictEqual(u.box.puts[0].base, "clean");
  assert.strictEqual(u.box.puts[0].runtime, "box");
});

test("Advanced on a host profile offers the CLAUDE.md imports row, with no Applies tag", async () => {
  const t = page({ metaLoaded: true, bundleImports: true });
  await openAdv(t, "runbook-host", { imports_off: true });
  const cb = field(t, "imports_off");
  assert.ok(cb, "the imports checkbox is drawn on a host profile");
  assert.strictEqual(cb.checked, false);
  assert.strictEqual(byCls(cb.parent, "pfv-applies").length, 0);
  // Saved with something else changed: the stored imports_off stays.
  typeArgs(t, "--x");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.strictEqual(t.box.puts[0].imports_off, true);
  assert.strictEqual(t.box.puts[0].runtime, "host");
});

test("Advanced: the other options are drawn the old form's way and only what the user set is written", async () => {
  const defs = OPTION_DEFS.concat([
    { key: "verbosity", label: "Verbosity", type: "enum", choices: ["quiet", "normal", "loud"], bins: ["claude"] },
    { key: "profile_pack", label: "Pack", type: "enum", choices: ["a", "b", "c", "d", "e"], bins: ["claude"] },
    { key: "shell_only", label: "Shell only", type: "bool", bins: ["bash"] },
  ]);
  const t = page({ optionDefs: defs });
  await openAdv(t, "aws-ops", { options: { model: "claude-opus-5-5", effort: "high", legacy_key: "keep me" } });
  assert.deepStrictEqual(advLabels(t).slice(1, 3), ["Verbosity", "Pack"]);
  assert.ok(hasCls("seg")(field(t, "options.verbosity")), "three choices: a segmented control");
  assert.strictEqual(field(t, "options.profile_pack").tag, "select", "five: a select");
  assert.deepStrictEqual(Array.from(field(t, "options.profile_pack").children).map((o) => o.textContent), ["(not set)", "a", "b", "c", "d", "e"]);
  assert.strictEqual(field(t, "options.shell_only"), undefined, "an option of another command is not drawn");
  assert.ok(byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden, "nothing changed yet");
  advTick(t, "options.skip_permissions", true);
  field(t, "options.profile_pack").value = "c"; field(t, "options.profile_pack").onchange();
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { model: "claude-opus-5-5", effort: "high", legacy_key: "keep me", skip_permissions: true, profile_pack: "c" });
  // Untouched, an option that was never stored is not written as false; one stored as false stays false; unchecking a stored true says false.
  const u = page();
  await openAdv(u, "aws-ops", { options: { model: "claude-opus-5-5", skip_permissions: false } });
  typeArgs(u, "--x");
  await clickBtn(advOf(u), "Save");
  assert.deepStrictEqual(u.box.puts[0].options, { model: "claude-opus-5-5", skip_permissions: false });
  const n = page();
  await openAdv(n, "aws-ops");
  typeArgs(n, "--x");
  await clickBtn(advOf(n), "Save");
  assert.deepStrictEqual(n.box.puts[0].options, { model: "claude-opus-5-5", effort: "high" });
  const off = page();
  await openAdv(off, "aws-ops", { options: { model: "claude-opus-5-5", skip_permissions: true } });
  assert.strictEqual(field(off, "options.skip_permissions").checked, true);
  advTick(off, "options.skip_permissions", false);
  await clickBtn(advOf(off), "Save");
  assert.deepStrictEqual(off.box.puts[0].options, { model: "claude-opus-5-5", skip_permissions: false });
});

test("Advanced: arguments are one per line, blanks dropped; emptying them removes the key", async () => {
  const t = page();
  await openAdv(t, "aws-ops", { args: ["--a", "--b value"] });
  assert.strictEqual(field(t, "args").value, "--a\n--b value");
  typeArgs(t, "  --a \n\n--c\n  \n");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden, false);
  await clickBtn(advOf(t), "Save");
  assert.deepStrictEqual(t.box.puts[0].args, ["--a", "--c"]);
  const e = page();
  await openAdv(e, "aws-ops", { args: ["--a"] });
  typeArgs(e, "");
  await clickBtn(advOf(e), "Save");
  assert.ok(!("args" in e.box.puts[0]));
});

test("Advanced: an emptied list says its line, in the mockup's words for a box and for this machine; a blank row is not a variable", async () => {
  const t = page();
  await openAdv(t, "aws-ops", { env: { KEEP: "1" } });
  clickBtn(advOf(t), "+ Add variable");
  typeRow(envRowsOf(t)[1], "ADDED", " v ");
  await clickBtn(advOf(t), "Save");
  assert.deepStrictEqual(t.box.puts[0].env, { KEEP: "1", ADDED: "v" }, "values are trimmed");
  const none = page();
  await openAdv(none, "aws-ops");
  assert.deepStrictEqual(envRowsOf(none), []);
  assert.deepStrictEqual(texts(advOf(none), "pfv-hint").filter((x) => /^None/.test(x)), ["None. The agent gets the box's minimal environment."]);
  const host = page(WITH_STORE);
  await openAdv(host, "runbook-host");
  assert.deepStrictEqual(texts(advOf(host), "pfv-hint").filter((x) => /^None/.test(x)), ["None added on top of the starting environment."]);
  // The line goes when a row is added and comes back when it is taken away again.
  addByName(host);
  assert.deepStrictEqual(texts(advOf(host), "pfv-hint").filter((x) => /^None/.test(x)), []);
  assert.deepStrictEqual(texts(envRowsOf(host)[0], "pfv-k"), ["Secret"]);
  rowRm(envRowsOf(host)[0]).click();
  assert.deepStrictEqual(texts(advOf(host), "pfv-hint").filter((x) => /^None/.test(x)), ["None added on top of the starting environment."]);
  // A row added and left blank is not a variable.
  const b = page(WITH_STORE);
  await openAdv(b, "aws-ops");
  clickBtn(advOf(b), "+ Add variable");
  addByName(b);
  assert.strictEqual(await clickBtn(advOf(b), "Save"), true);
  assert.ok(!("env" in b.box.puts[0]) && !("secrets" in b.box.puts[0]));
});

test("Advanced: replies are offered for a claude command on an instance that has them, and the stored value is kept when they are not", async () => {
  const on = page({ repliesEnabled: true });
  await openAdv(on, "aws-ops");
  assert.strictEqual(field(on, "replyable").checked, false);
  advTick(on, "replyable", true);
  await clickBtn(advOf(on), "Save");
  assert.strictEqual(on.box.puts[0].replyable, true);
  const clear = page({ repliesEnabled: true });
  await openAdv(clear, "aws-ops", { replyable: true });
  assert.strictEqual(field(clear, "replyable").checked, true);
  advTick(clear, "replyable", false);
  await clickBtn(advOf(clear), "Save");
  assert.ok(!("replyable" in clear.box.puts[0]));
  // The same when the instance's answer lands after the box was ticked.
  const late = page({ repliesEnabled: true });
  await openAdv(late, "aws-ops");
  advTick(late, "replyable", true);
  late.box.repliesEnabled = false;
  await clickBtn(advOf(late), "Save");
  assert.ok(!("replyable" in late.box.puts[0]));
  // The instance has replies off: no row, the profile's default stays.
  const off = page({ repliesEnabled: false });
  await openAdv(off, "aws-ops", { replyable: true });
  assert.strictEqual(field(off, "replyable"), undefined);
  typeArgs(off, "--x");
  await clickBtn(advOf(off), "Save");
  assert.strictEqual(off.box.puts[0].replyable, true);
  // Not a claude command: replies are claude-only.
  const shell = page({ repliesEnabled: true });
  await openAdv(shell, "aws-ops", { bin: "bash", replyable: true });
  assert.strictEqual(field(shell, "replyable"), undefined);
  typeArgs(shell, "--x");
  await clickBtn(advOf(shell), "Save");
  assert.strictEqual(shell.box.puts[0].replyable, true);
});

test("Advanced: a refusal that names args, an option, the variables or the base goes under that field", async () => {
  // under: the node the refusal's line must share a field with.
  const refuse = async (open, fieldPath, under) => {
    const t = page({ repliesEnabled: true });
    await open(t);
    typeArgs(t, "--x");
    t.box.putFail = apiErr(400, { error: 'profile "aws-ops": refused', field: fieldPath });
    assert.strictEqual(await clickBtn(advOf(t), "Save"), false);
    assert.deepStrictEqual(texts(advOf(t), "pfv-top-err"), [], "not at the top: " + fieldPath);
    const shown = byCls(advOf(t), "pfv-ferr").filter((n) => !n.hidden);
    assert.strictEqual(shown.length, 1, "one refusal for " + fieldPath);
    assert.ok(under(shown[0].parent), "and it is in the field of " + fieldPath);
    return t;
  };
  const hasField = (key) => (n) => n.all((x) => x.dataset && x.dataset.pfvField === key).length > 0;
  const hasRows = (n) => byCls(n, "pfv-env").length > 0;
  const t = await refuse((x) => openAdv(x, "aws-ops"), "args", hasField("args"));
  await refuse((x) => openAdv(x, "aws-ops"), "options.skip_permissions", hasField("options.skip_permissions"));
  await refuse((x) => openAdv(x, "aws-ops"), "env", hasRows);
  await refuse((x) => openAdv(x, "aws-ops"), "secrets[0]", hasRows);
  await refuse((x) => openAdv(x, "runbook-host"), "base", hasField("base"));
  // The refusal goes when its field changes.
  typeArgs(t, "--y");
  assert.deepStrictEqual(advErrs(t), []);
});

test("Advanced: a refused save in another block opens Advanced as a repair form with the refusal under its field", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": args refused', field: "args" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.ok(advOf(t).className.includes("pfv-editing"), "Advanced opened to show it");
  assert.strictEqual(advErrs(t).length, 1);
  assert.ok(field(t, "args"));
});

test("every top-level name in pfv-advanced.js is unique across the page scripts", () => {
  const names = (src) => new Set([...src.matchAll(/^(?:async\s+)?(?:function\s+|const\s+|let\s+|var\s+)([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]));
  const mine = names(fs.readFileSync(path.join(STATIC, "pfv-advanced.js"), "utf8"));
  assert.ok(mine.size > 8);
  assert.ok([...mine].every((n) => /^(pfa|PFA_)/.test(n)), "every name is pfa/PFA_ prefixed: " + [...mine].join(", "));
  const clashes = [];
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js") && x !== "pfv-advanced.js")) {
    for (const n of names(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (mine.has(n)) clashes.push(n + " (" + f + ")");
  }
  assert.deepStrictEqual(clashes, []);
});

test("More settings registers its editor through the seam, and index.html loads it after profilepage.js and pfv-workspace.js", () => {
  const t = page();
  assert.ok(t.run("PFV_EDITORS").more, "more registered itself");
  assert.throws(() => t.box.pfvRegisterEditor("more", {}), /registered twice: more/);
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("profilepage.js") > 0 && at("pfv-advanced.js") > at("profilepage.js") && at("pfv-advanced.js") > at("pfv-workspace.js"));
  assert.ok(at("envrows.js") > 0 && at("envrows.js") < at("pfv-advanced.js") && at("importsmodel.js") < at("pfv-advanced.js"));
});

// --- the agent command and the options it takes (R33) ---------------------------------------------------------------------

// A claude profile with a Claude-only option (the example config has exactly this), one every command takes, and one no definition names.
const CLAUDE_OPTS = { model: "claude-opus-5-5", effort: "high", skip_permissions: true, all_bins: true, legacy_key: "keep me" };
const ALL_BINS_DEFS = OPTION_DEFS.concat([{ key: "all_bins", label: "Everywhere", type: "bool" }]);
const pickBin = (t, bin) => { const s = field(t, "bin"); s.value = bin; s.onchange(); };

test("changing the agent command drops options that do not apply to the new command and keeps undefined keys", async () => {
  const t = page({ optionDefs: ALL_BINS_DEFS, repliesEnabled: true });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: Object.assign({}, CLAUDE_OPTS), replyable: true });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickBin(t, "bash");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts.length, 1);
  const body = t.box.puts[0];
  assert.strictEqual(body.bin, "bash");
  assert.ok(!("skip_permissions" in (body.options || {})), "the Claude-only option is not sent: the server would refuse the save");
  assert.deepStrictEqual(body.options, { all_bins: true, legacy_key: "keep me" }, "an option every command takes stays, and so does a key no definition names");
  assert.strictEqual(body.replyable, true, "replies are Advanced's and not this block's to drop");
  // What Advanced offers now is what bash takes: no Skip permissions, no replies row, and it still saves.
  edit(t, "more");
  assert.strictEqual(field(t, "options.skip_permissions"), undefined);
  assert.ok(field(t, "options.all_bins"));
  assert.strictEqual(field(t, "replyable"), undefined);
});

test("the same command, or another name for the same program, keeps every option; a command that takes it keeps it", async () => {
  const same = page({ optionDefs: ALL_BINS_DEFS });
  same.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: Object.assign({}, CLAUDE_OPTS) });
  await same.box.pfvShow("aws-ops");
  edit(same, "more");
  pickModel(same, "claude-sonnet-5");
  await clickBtn(blockOf(same, "more"), "Save");
  assert.deepStrictEqual(same.box.puts[0].options, Object.assign({}, CLAUDE_OPTS, { model: "claude-sonnet-5" }), "no command change, nothing dropped");
  // A path to claude is still claude (optApplies matches the program's name).
  const path = page({ optionDefs: ALL_BINS_DEFS });
  path.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: Object.assign({}, CLAUDE_OPTS) });
  await path.box.pfvShow("aws-ops");
  edit(path, "more");
  pickBin(path, "__other__");
  const txt = field(path, "bin-text");
  txt.value = "/usr/local/bin/claude"; txt.oninput(); txt.onchange();
  await clickBtn(blockOf(path, "more"), "Save");
  assert.strictEqual(path.box.puts[0].bin, "/usr/local/bin/claude");
  assert.strictEqual(path.box.puts[0].options.skip_permissions, true);
});

test("Advanced follows the command the open Agent block will save: its options go from the form, and the one save drops them", async () => {
  const t = page({ optionDefs: ALL_BINS_DEFS, repliesEnabled: true });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: Object.assign({}, CLAUDE_OPTS), replyable: true });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickBin(t, "bash");
  // The save is refused for something Advanced owns, so Advanced opens beside the Agent block with the command still pending.
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": args refused', field: "args" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.ok(advOf(t).className.includes("pfv-editing"));
  assert.strictEqual(field(t, "options.skip_permissions"), undefined, "bash does not take it, so it is not offered");
  assert.ok(field(t, "options.all_bins"));
  assert.strictEqual(field(t, "replyable"), undefined, "nor replies");
  t.box.putFail = null;
  typeArgs(t, "--x");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), true);
  const body = t.box.puts[t.box.puts.length - 1];
  assert.strictEqual(body.bin, "bash");
  assert.deepStrictEqual(body.options, { all_bins: true, legacy_key: "keep me" });
  assert.deepStrictEqual(body.args, ["--x"]);
  assert.strictEqual(body.replyable, true, "the stored default stays");
});

// --- "+ Add secret" is a menu (#341 P1, spec A) -----------------------------------------------------------------------------

const secretMenu = (t) => { clickBtn(advOf(t), "+ Add secret"); return optsOf(t, "more"); };
const menuTitles = (t) => secretMenu(t).map(optName);

test("+ Add secret opens a menu; By name only with secret sources", async () => {
  const none = page({ secretSources: [] });
  await openAdv(none, "aws-ops");
  assert.deepStrictEqual(menuTitles(none), ["Claude login", "A service token"]);
  assert.strictEqual(envRowsOf(none).length, 0, "the click adds no row");
  assert.strictEqual(popOf(none, "more").getAttribute("role"), "dialog");
  assert.strictEqual(none.run("pfvState").picker, "more");
  assert.deepStrictEqual(texts(popOf(none, "more"), "pfv-opt-s"), ["Pick the account this project signs in with.", "An API key or token for a service. It only reaches that service's hosts."]);
  const other = page({ secretSources: [] });
  await openAdv(other, "aws-ops", { bin: "codex" });
  assert.deepStrictEqual(menuTitles(other), ["A service token"], "Claude login is Claude's");
  const some = page(WITH_STORE);
  await openAdv(some, "aws-ops");
  const opts = secretMenu(some);
  assert.deepStrictEqual(opts.map(optName), ["Claude login", "A service token", "By name (older form)"]);
  assert.deepStrictEqual(texts(opts[2], "pfv-opt-s"), ["Resolved from the credential store."]);
  opts[2].click();
  assert.strictEqual(envRowsOf(some).length, 1);
  assert.deepStrictEqual(texts(envRowsOf(some)[0], "pfv-k"), ["Secret"]);
  assert.strictEqual(Node.focused, rowName(envRowsOf(some)[0]), "what the old direct click did: focus on the name");
  assert.strictEqual(some.run("pfvState").picker, "", "the menu closed");
  // Every source in words, in config order.
  const all = page({ secretSources: [{ type: "store" }, { type: "file", path: "/etc/cb/s.env" }, { type: "env" }] });
  await openAdv(all, "aws-ops");
  assert.deepStrictEqual(texts(secretMenu(all)[2], "pfv-opt-s"), ["Resolved from the credential store, the file /etc/cb/s.env and the CuliBox service's environment."]);
});

test("the + Add secret link toggles the menu, and Esc closes it with focus back on the link", async () => {
  const t = page();
  await openAdv(t, "aws-ops");
  const link = field(t, "add");
  assert.strictEqual(link.getAttribute("aria-expanded"), "false");
  clickBtn(advOf(t), "+ Add secret");
  assert.strictEqual(field(t, "add").getAttribute("aria-expanded"), "true");
  assert.strictEqual(Node.focused, optsOf(t, "more")[0], "focus goes to the first option");
  clickBtn(advOf(t), "+ Add secret");
  assert.strictEqual(t.run("pfvState").picker, "", "a second click closes it");
  assert.strictEqual(Node.focused, field(t, "add"));
  clickBtn(advOf(t), "+ Add secret");
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  docClick(t, field(t, "base"));
  assert.strictEqual(t.run("pfvState").picker, "", "a click outside closes it");
});

test("By name is hidden before meta answers", async () => {
  const t = page({ metaLoaded: false, secretSources: [{ type: "store" }] });
  await openAdv(t, "aws-ops");
  assert.deepStrictEqual(menuTitles(t), ["Claude login", "A service token"]);
});

test("a stored secret says nothing about sources until meta answers, then the true hint", async () => {
  const t = page({ metaLoaded: false, secretSources: null });
  await openAdv(t, "aws-ops", { secrets: ["OLD_TOKEN"] });
  assert.strictEqual(rowName(envRowsOf(t)[0]).value, "OLD_TOKEN", "the row is there to edit");
  assert.deepStrictEqual(texts(envRowsOf(t)[0], "pfv-hint"), [], "no claim about sources before meta answers");
  // A meta answer never redraws an open block (pfvRefresh), so the form keeps saying nothing: stale, not wrong. The next time the
  // form is drawn (here: the menu opening) it says the true thing, and keeps what the row holds.
  t.box.metaLoaded = true;
  t.box.pfvMetaChanged();
  assert.deepStrictEqual(texts(envRowsOf(t)[0], "pfv-hint"), []);
  // metaLoaded alone is not enough: the sources arrive with applyCredLists, after it.
  clickBtn(advOf(t), "+ Add secret");
  assert.deepStrictEqual(texts(envRowsOf(t)[0], "pfv-hint"), [], "sources still unknown");
  t.box.secretSources = [];
  clickBtn(advOf(t), "+ Add secret");
  clickBtn(advOf(t), "+ Add secret");
  assert.deepStrictEqual(texts(envRowsOf(t)[0], "pfv-hint"), [t.box.pfaSecretHint([])]);
  assert.strictEqual(rowName(envRowsOf(t)[0]).value, "OLD_TOKEN");
  // The same form opened after the answer: the hint is there at once.
  const late = page({ secretSources: [{ type: "env" }] });
  await openAdv(late, "aws-ops", { secrets: ["OLD_TOKEN"] });
  assert.deepStrictEqual(texts(envRowsOf(late)[0], "pfv-hint"), ["Resolved at start from the CuliBox service's environment."]);
});

test("Claude login follows the command the open Agent block will save", async () => {
  // The Agent block holds a pending command that is not Claude: its account select is not drawn, so the menu does not offer it.
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickBin(t, "bash");
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": args refused', field: "args" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.ok(advOf(t).className.includes("pfv-editing"));
  assert.deepStrictEqual(menuTitles(t), ["A service token"], "the stored command is claude, the pending one is not");
  // The other way round: stored bash, pending claude: the account select is there, so the item is.
  const u = page();
  u.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { bin: "bash" });
  await u.box.pfvShow("aws-ops");
  edit(u, "more");
  pickBin(u, "claude");
  u.box.putFail = apiErr(400, { error: 'profile "aws-ops": args refused', field: "args" });
  assert.strictEqual(await clickBtn(blockOf(u, "more"), "Save"), false);
  assert.deepStrictEqual(menuTitles(u), ["Claude login", "A service token"]);
  // More settings holds the pending command, so the login block cannot open over it: refused in place, focus back on + Add secret.
  optBtn(u, "more", "Claude login").click();
  assert.strictEqual(u.run("pfvState").openBlock, "more");
  assert.deepStrictEqual(texts(blockOf(u, "more"), "pfv-st-nudge"), ["Save or discard these changes first"]);
  assert.strictEqual(Node.focused, u.run("pfvState").edits.more.fields.add);
});

test("stored secrets show a true hint and round-trip", async () => {
  const none = page({ secretSources: [] });
  await openAdv(none, "aws-ops", { secrets: ["OLD_TOKEN"] });
  const hint = t0 => texts(envRowsOf(t0)[0], "pfv-hint");
  assert.deepStrictEqual(hint(none), [none.box.pfaSecretHint([])]);
  assert.deepStrictEqual(hint(none), ["No secret source is configured, so a session with this project will refuse to start. Use a service token instead."]);
  assert.strictEqual(rowName(envRowsOf(none)[0]).value, "OLD_TOKEN", "the row stays, editable");
  typeArgs(none, "--x");
  assert.strictEqual(await clickBtn(advOf(none), "Save"), true);
  assert.deepStrictEqual(none.box.puts[0].secrets, ["OLD_TOKEN"]);
  const file = page({ secretSources: [{ type: "file", path: "/etc/cb/s.env" }] });
  await openAdv(file, "aws-ops", { secrets: ["OLD_TOKEN"] });
  assert.deepStrictEqual(hint(file), ["Resolved at start from the file /etc/cb/s.env."]);
});

test("the secret pointers say a service token means Box only where adding one moves the project: not on Box, not on a project saved as Host", async () => {
  const boxHint = "No secret source is configured, so a session with this project will refuse to start. Use a service token instead.";
  // runbook-host is saved as Host: it may hold a token and stays there, so the line does not send it to Box. The menu's line does not
  // claim the token only reaches its service: on Host nothing limits it.
  const host = page({ secretSources: [] });
  await openAdv(host, "runbook-host", { secrets: ["OLD_TOKEN"] });
  assert.deepStrictEqual(texts(envRowsOf(host)[0], "pfv-hint"), [boxHint]);
  assert.deepStrictEqual(menuTitles(host), ["Claude login", "A service token"], "the item stays on every tier");
  assert.deepStrictEqual(texts(popOf(host, "more"), "pfv-opt-s"), ["Pick the account this project signs in with.", "An API key or token for a service."]);
  // Sources configured: the hint names them whatever the tier.
  const withSrc = page({ secretSources: [{ type: "store" }] });
  await openAdv(withSrc, "runbook-host", { secrets: ["OLD_TOKEN"] });
  assert.deepStrictEqual(texts(envRowsOf(withSrc)[0], "pfv-hint"), ["Resolved at start from the credential store."]);
  // A box profile: both strings as before.
  const box = page({ secretSources: [] });
  await openAdv(box, "aws-ops", { secrets: ["OLD_TOKEN"] });
  assert.deepStrictEqual(texts(envRowsOf(box)[0], "pfv-hint"), [boxHint]);
  assert.strictEqual(box.box.pfaSecretHint([], false), box.box.pfaSecretHint([]));
  // No explicit runtime and an instance that defaults to Host: its first token does move it to Box (pfAutoBox), and both lines say so.
  const movesHint = box.run("PFA_SECRET_NO_SOURCE_NOT_BOX");
  assert.strictEqual(box.box.pfaSecretHint([], true), movesHint);
  assert.match(movesHint, /refuse to start.*Box tier/, "the true half of the line stays");
  const dflt = page({ secretSources: [], profiles: [view("plain", { runtime: "host" })] });
  dflt.box.docs.plain = { name: "plain", bin: "claude", rev: "r9", secrets: ["OLD_TOKEN"] };
  await dflt.box.pfvShow("plain");
  edit(dflt, "more");
  assert.deepStrictEqual(texts(envRowsOf(dflt)[0], "pfv-hint"), [movesHint]);
  menuTitles(dflt);
  assert.strictEqual(texts(popOf(dflt, "more"), "pfv-opt-s")[1], "An API key or token for a service. It needs the Box tier.");
});

test("pfaSourcesWords and pfaSecretHint say each source, in config order", () => {
  const t = page();
  assert.strictEqual(t.box.pfaSourcesWords([]), "");
  assert.strictEqual(t.box.pfaSourcesWords([{ type: "env" }, { type: "store" }]), "the CuliBox service's environment and the credential store");
  assert.strictEqual(t.box.pfaSecretHint([{ type: "store" }]), "Resolved at start from the credential store.");
});

test("Claude login opens the Claude login block on the account select", async () => {
  const t = page();
  await openAdv(t, "aws-ops");
  secretMenu(t);
  optBtn(t, "more", "Claude login").click();
  assert.strictEqual(t.run("pfvState").openBlock, "login");
  assert.strictEqual(Node.focused, t.run("pfvState").edits.login.fields.account);
  assert.strictEqual(t.run("pfvState").picker, "");
});

test("a service token with none defined opens the New service token drawer", async () => {
  const t = page({ stEntries: [] });
  const asked = [];
  t.box.pfvOpenDrawer = (kind, id) => { asked.push([kind, id]); return true; };
  await openAdv(t, "aws-ops");
  secretMenu(t);
  optBtn(t, "more", "A service token").click();
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.deepStrictEqual(asked, [["token", "access"]]);
  // With some defined: the Cloud block's picker, open.
  const some = page();
  await openAdv(some, "aws-ops");
  secretMenu(some);
  optBtn(some, "more", "A service token").click();
  assert.strictEqual(some.run("pfvState").openBlock, "access");
  assert.strictEqual(some.run("pfvState").edits.access.ui.picker, true);
  assert.ok(optBtn(some, "access", "grafana-prod"), "the tokens are offered");
});

test("menu choices keep unsaved Advanced edits", async () => {
  for (const [pick, drawer] of [["Claude login", false], ["A service token", false], ["A service token", true]]) {
    const t = page(drawer ? { stEntries: [] } : {});
    const asked = [];
    t.box.pfvOpenDrawer = (kind) => { asked.push(kind); return true; };
    await openAdv(t, "aws-ops");
    clickBtn(advOf(t), "+ Add variable");
    typeRow(envRowsOf(t)[0], "KEEP", "1");
    secretMenu(t);
    optBtn(t, "more", pick).click();
    const label = pick + (drawer ? " (none defined)" : "");
    assert.strictEqual(t.run("pfvState").openBlock, "more", label);
    assert.deepStrictEqual(asked, [], label);
    assert.deepStrictEqual(envRowsOf(t).map((r) => rowInputs(r).map((i) => i.value)), [["KEEP", "1"]], label);
    assert.strictEqual(t.box.puts.length, 0, label);
    assert.strictEqual(t.run("pfvState").picker, "", label + ": the menu closed");
    assert.strictEqual(Node.focused, field(t, "add"), label + ": focus is back on the link");
    assert.ok(unsaved(t), label);
  }
});

// --- a row that was added and left blank is no change (R34) ----------------------------------------------------------------------

const leaveAsk = (t) => t.calls.filter((c) => c.startsWith("confirm:")).length;

test("a blank added env row does not make the block dirty", async () => {
  const t = page(WITH_STORE);
  await openAdv(t, "aws-ops", { env: { KEEP: "1" } });
  clickBtn(advOf(t), "+ Add variable");
  addByName(t);
  assert.strictEqual(envRowsOf(t).length, 3, "the rows are there to type in");
  assert.ok(!unsaved(t), "no Unsaved changes in the header");
  assert.deepStrictEqual(texts(advOf(t), "pfv-st-dirty"), [], "nor in the footer");
  assert.strictEqual(byText(advOf(t), "button", "Cancel").length, 1);
  assert.strictEqual(t.run("pfvState").pending, false);
  // Leaving asks nothing and sends nothing.
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true);
  assert.strictEqual(leaveAsk(t), 0);
  assert.strictEqual(t.box.puts.length, 0);
  // Typing in one is a change; emptying it again is not; a value with no name is a change (it is a mistake the check will say).
  typeRow(envRowsOf(t)[1], "NEW");
  assert.ok(unsaved(t));
  typeRow(envRowsOf(t)[1], "");
  assert.ok(!unsaved(t));
  typeRow(envRowsOf(t)[1], "", "v");
  assert.ok(unsaved(t));
  typeRow(envRowsOf(t)[1], "", "");
  assert.ok(!unsaved(t));
  // A blank row that was removed again is nothing either.
  rowRm(envRowsOf(t)[2]).click();
  assert.ok(!unsaved(t));
  assert.strictEqual(envRowsOf(t).length, 2);
});

test("a blank added folder or domain row does not make the block dirty", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Website").click();
  assert.ok(field(t, "folder:1") && field(t, "domain:2"), "both rows are there to type in (after the one folder and two domains it holds)");
  assert.ok(unsavedNote(t).hidden, "no Unsaved changes");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-st-dirty"), []);
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true);
  assert.strictEqual(leaveAsk(t), 0);
  assert.strictEqual(t.box.puts.length, 0);
  // Typing is a change, emptying it is not.
  const f = field(t, "folder:1");
  f.value = "/home/you/x"; f.oninput();
  assert.strictEqual(unsavedNote(t).hidden, false);
  f.value = ""; f.oninput();
  assert.ok(unsavedNote(t).hidden);
  const d = field(t, "domain:2");
  d.value = "api.example.net"; d.oninput();
  assert.strictEqual(unsavedNote(t).hidden, false);
  d.value = "  "; d.oninput();
  assert.ok(unsavedNote(t).hidden, "blank is blank");
  // A GitHub owner row with no owner and no repos is just as empty (a save drops it), even though it already signs in with something.
  const g = cloudPage();
  await g.box.pfvShow("aws-ops");
  clickBtn(blockOf(g, "access"), "+ Add access");
  optBtn(g, "access", "Another org or user").click();
  assert.ok(field(g, "gh:1:owner"), "the owner row is there");
  assert.ok(unsavedNote(g).hidden);
  const owner = field(g, "gh:1:owner");
  owner.value = "culiops"; owner.oninput();
  assert.strictEqual(unsavedNote(g).hidden, false);
});

// --- the host switch, the unsaved guard and the Esc layers (spec 5.5) -----------------------------------------------------

// CLOUD_DOC's credentials as the question names them (profileform.js pfCredsPhrase).
const CLOUD_CREDS = "tokens grafana-prod, sentry-staging; GitHub culiops; AWS prod-read, staging-read";
// A confirm that records what it was asked and answers `ans` (a value, or a function of what was asked).
function recordAsks(t, ans) {
  t.box.asked = [];
  t.box.askConfirm = async (o) => { t.box.asked.push(o); return typeof ans === "function" ? ans(o) : ans; };
  return t.box.asked;
}
const extraRows = (o) => {
  const dl = o.extra.find((n) => n.className === "ask-list");
  const kids = dl.children;
  return kids.filter((_, i) => i % 2 === 0).map((dt, i) => [dt.textContent, kids[i * 2 + 1].textContent]);
};
// A template's row is in the nav's Templates fold (UI simplify U11), which is opened first, as the user does.
const nav = (t, name) => navRow(t, name) || (openTemplates(t), navRow(t, name));
const navRow = (t, name) => byCls(t.els["pf-navlist"], "pfv-ni").find((n) => n.dataset.pfvName === name);
const dirtyAgent = async (t, name) => {
  await t.box.pfvShow(name || "aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
};
// What a forced close kept (pfvKept), as plain data so it compares across the sandbox's realm; null when nothing is.
const keptOf = (t) => { const k = t.run("pfvKept"); return k === null ? null : JSON.parse(JSON.stringify(k)); };

test("pfvConfirmHost: today's words and button, Cancel focused, the credentials that come along, and under the body what a host save would remove, by kind", async () => {
  const t = cloudPage();
  const asked = recordAsks(t, true);
  await t.box.pfvShow("aws-ops");
  // No Folder edit can send a project with folders or websites to Host (Host is off for it); the question itself still lists them.
  assert.strictEqual(await t.box.pfvConfirmHost(CLOUD_DOC), true);
  const o = asked[0];
  assert.strictEqual(o.title, "Save as host");
  assert.strictEqual(o.confirmLabel, "Save as host");
  assert.strictEqual(o.danger, true);
  assert.strictEqual(o.focusCancel, true);
  assert.strictEqual(o.body, 'Sessions from "aws-ops" will run with no container, as your user, with everything you can reach: your whole home directory, your SSH keys, your Docker socket. Its credentials (' + CLOUD_CREDS + ') come along as the default, not a limit: any program running as you can get them.');
  assert.deepStrictEqual(Array.from(o.extra, (n) => n.className), ["ask-note", "ask-list", "ask-q"]);
  assert.strictEqual(o.extra[0].textContent, "On Host a project cannot hold these, so saving also removes them from aws-ops:");
  assert.strictEqual(o.extra[2].textContent, "Save it that way?");
  assert.deepStrictEqual(extraRows(o), [["Folder it can read", "/home/you/other-repo/docs"], ["Websites", "api.example.com, *.example.org"]], "the credentials stay, so they are not in the list of what goes");
  const dds = o.extra[1].children.filter((n) => n.tag === "dd");
  assert.deepStrictEqual(dds.map((d) => byCls(d, "ask-mono").length), [1, 2]);
  const old = Object.assign({}, CLOUD_DOC, { egress_open: true, aws: { source_profile: "s", region: "eu-west-1", label: "old-aws" } });
  await t.box.pfvConfirmHost(old);
  assert.match(asked[1].body, /; AWS prod-read, staging-read, old-aws\) come along/, "an old-style AWS setting comes along too, by its label");
  assert.deepStrictEqual(extraRows(asked[1]).slice(-1), [["Websites", "CuliBox's proxy and its list of websites"]]);
});

test("Host on a project that holds nothing box-only asks the plain question, with no list, and the button reads Save as host… in red", async () => {
  const p = page();
  const a2 = recordAsks(p, false);
  await p.box.pfvShow("infra-terraform");
  edit(p, "folder");
  segBtn(p, "host").click();
  const btn = byText(blockOf(p, "folder"), "button", "Save as host…")[0];
  assert.ok(btn.className.includes("pfv-btn-host") && btn.className.includes("btn-primary"), "still the one primary of the view, restyled red on clear");
  await clickBtn(blockOf(p, "folder"), "Save as host…");
  assert.strictEqual(a2[0].extra, undefined);
  assert.match(a2[0].body, /Save it that way\?$/);
});

test("cancelling the host confirm saves nothing", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  segBtn(t, "host").click();
  const saved = await clickBtn(blockOf(t, "folder"), "Save as host…");
  assert.strictEqual(saved, false);
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(t.box.puts.length, 0, "no PUT");
  assert.strictEqual(t.run("pfvState").openBlock, "folder", "the form stays");
  assert.strictEqual(field(t, "runtime").dataset.value, "host", "with host still chosen");
  assert.strictEqual(t.run("pfvState").saving, false);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-top-err"), []);
  // A save that stays a box asks nothing.
  clickBtn(blockOf(t, "folder"), "Discard");
  edit(t, "access");
  tick(t, "egress_open", true);
  asked.length = 0;
  await saveBlock(t, "access");
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.box.puts.length, 1);
});

test("a host profile saved from another block asks nothing, and a box profile saved from another block while Folder has host chosen does", async () => {
  const h = page();
  const hAsked = recordAsks(h, true);
  await h.box.pfvShow("runbook-host");
  edit(h, "more");
  pickModel(h, "claude-sonnet-5");
  await saveBlock(h, "more");
  assert.strictEqual(hAsked.length, 0, "it already is host");
  assert.strictEqual(h.box.puts.length, 1);

  const t = page();
  const asked = recordAsks(t, true);
  await t.box.pfvShow("infra-terraform");
  edit(t, "folder");
  segBtn(t, "host").click();
  // A repair-style second block holds a change too: both footers save the same merged profile.
  const rec = t.box.pfvOpenRepair("more");
  rec.values.options.model = "claude-sonnet-5";
  t.box.pfvRender();
  await saveBlock(t, "more");
  assert.strictEqual(asked.length, 1, "the host switch rides along, so it is asked");
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.strictEqual(t.box.puts[0].options.model, "claude-sonnet-5");
});

test("a private copy cannot choose host: Host is off with its reason, and a stale Host is refused before anything is asked or sent", async () => {
  const t = clonePage();
  const asked = recordAsks(t, true);
  await t.box.pfvShow("gitops-clone");
  edit(t, "folder");
  assert.strictEqual(segBtn(t, "host").disabled, true);
  assert.strictEqual(segBtn(t, "host").getAttribute("title"), "Box, because this project has a private copy. Host is one click away in New session.");
  t.run("pfvState").edits.folder.values.tier = "host";
  t.run("pfvPaint()");
  assert.strictEqual(await t.box.pfvSaveBlock("folder"), false);
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.box.puts.length, 0);
  assert.deepStrictEqual(texts(blockOf(t, "folder"), "pfv-ferr"), ["A private copy needs a box. In More settings, choose 'Work in this folder' first."], "under New session opens on");
});

test("leaving with unsaved changes asks; Discard leaves, Keep editing stays: switching profile", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  t.box.pfvRenderNav();
  await dirtyAgent(t);
  nav(t, "infra-terraform").click();
  await settle();
  assert.strictEqual(asked.length, 1);
  assert.deepStrictEqual([asked[0].title, asked[0].confirmLabel, asked[0].cancelLabel, asked[0].danger], ["Discard unsaved changes?", "Discard", "Keep editing", true]);
  assert.strictEqual(asked[0].focusCancel, true, "Keep editing is focused: Enter must not drop the changes");
  assert.strictEqual(t.run("pfvState").name, "aws-ops", "Keep editing stays");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5", "what was typed is still there");
  recordAsks(t, true);
  nav(t, "infra-terraform").click();
  await settle();
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["infra-terraform"]);
});

test("switching profile with nothing changed asks nothing, ends an open block and does not ask for the profile already shown", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  t.box.pfvRenderNav();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  nav(t, "aws-ops").click();
  await settle();
  assert.strictEqual(t.run("pfvState").openBlock, "more", "the profile on screen: nothing happens");
  nav(t, "runbook-host").click();
  await settle();
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
});

test("leaving with unsaved changes asks; Discard leaves, Keep editing stays: another Settings tab", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  await dirtyAgent(t);
  assert.strictEqual(t.box.pfvTabLeave("manage"), true, "Profiles itself is not leaving");
  const keep = t.box.pfvTabLeave("creds");
  assert.ok(keep && typeof keep.then === "function", "a question is a promise");
  assert.strictEqual(await keep, false);
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(t.run("pfvState").pending, true);
  recordAsks(t, true);
  assert.strictEqual(await t.box.pfvTabLeave("creds"), true);
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.strictEqual(t.box.pfvTabLeave("creds"), true, "nothing left to ask");
});

test("leaving with unsaved changes asks; Discard leaves, Keep editing stays: Esc and closing the page, through pagehost's hook", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  assert.strictEqual(t.box.pageLeaveHook, t.box.pfvPageLeave, "the page registers its hook");
  await dirtyAgent(t);
  for (const why of ["esc", undefined]) {
    assert.strictEqual(await t.box.pageLeaveHook(why), false, "Keep editing: the page stays (" + why + ")");
  }
  assert.strictEqual(asked.length, 2);
  assert.strictEqual(t.run("pfvState").pending, true);
  recordAsks(t, true);
  assert.strictEqual(await t.box.pageLeaveHook("esc"), true);
  assert.strictEqual(t.run("pfvState").pending, false);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  // Clean: no question, true at once (not a promise), so a caller that does not wait still sees the page shut.
  const c = page();
  const cAsked = recordAsks(c, false);
  await c.box.pfvShow("aws-ops");
  edit(c, "more");
  assert.strictEqual(c.box.pageLeaveHook(), true);
  assert.strictEqual(cAsked.length, 0);
  assert.deepStrictEqual(Object.keys(c.run("pfvState").edits), [], "an open block with no change ends with the page");
});

test("the profile page's hook and tab question stand down on a phone's modal and for any other page", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  await dirtyAgent(t);
  t.els["settings-modal"].classList.remove("as-page");
  assert.strictEqual(t.box.pageLeaveHook("esc"), true);
  assert.strictEqual(t.box.pfvTabLeave("creds"), true);
  assert.strictEqual(t.box.pfvHold(() => { throw new Error("not held"); }), false);
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.run("pfvState").pending, true, "and it drops nothing");
});

test("Discard ends the edit through pfvDropEdits: the folder picker is released", async () => {
  const t = page();
  recordAsks(t, true);
  const picker = await openWs(t);
  picker.pick("/home/you/other-folder");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(await t.box.pageLeaveHook("esc"), true);
  assert.strictEqual(picker.destroyed, true);
  // A clean leave releases it too.
  const c = page();
  const cp = await openWs(c);
  assert.strictEqual(c.box.pageLeaveHook(), true);
  assert.strictEqual(cp.destroyed, true);
});

test("a way out that is not the page's own (the old New profile button) asks first through pfvHold", async () => {
  const t = page();
  recordAsks(t, false);
  let again = 0;
  assert.strictEqual(t.box.pfvHold(() => again++), false, "nothing changed: not held");
  await dirtyAgent(t);
  assert.strictEqual(t.box.pfvHold(() => again++), true, "held");
  await settle();
  assert.strictEqual(again, 0, "Keep editing: it does not run");
  recordAsks(t, true);
  assert.strictEqual(t.box.pfvHold(() => again++), true);
  await settle();
  assert.strictEqual(again, 1, "Discard: it runs after the edit is gone");
  assert.strictEqual(t.run("pfvState").pending, false);
});

test("pfvEscTarget picks the innermost open layer", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  // The state is the layers: the "+ Add" choice is open while its block's rec.ui.picker is; the drawer is a flag.
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(t.run("pfvState").picker, "access");
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  t.run("pfvState").drawer = true;
  assert.strictEqual(t.box.pfvEscTarget(), "drawer", "the drawer hangs over the page and its pickers");
  t.els["ask-modal"] = { open: true };
  assert.strictEqual(t.box.pfvEscTarget(), "confirm", "a question over everything");
  t.els["ask-modal"].open = false;
  assert.strictEqual(t.box.pfvEscTarget(), "drawer");
  t.run("pfvState").drawer = false;
  assert.strictEqual(t.box.pfvEscTarget(), "picker", "the picker is still open under the drawer");
  t.run("pfvState").edits.access.ui.picker = false;
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  // An open Workspace folder dropdown is a picker too (it closes itself on Esc; the page must not also act).
  const p = page();
  const picker = await openWs(p);
  assert.strictEqual(p.box.pfvEscTarget(), "page");
  picker.open();
  assert.strictEqual(p.box.pfvEscTarget(), "picker");
  picker.close();
  assert.strictEqual(p.box.pfvEscTarget(), "page");
});

test("Esc with a picker open closes the picker only; the next Esc leaves the page", async () => {
  const t = cloudPage();
  const asked = recordAsks(t, false);
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(t.run("pfvState").picker, "access", "the picker sets the flag");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 1);
  assert.strictEqual(t.box.pageLeaveHook("esc"), false, "the page stays");
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-pick").length, 0, "the picker is gone");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"), "the block it opened from is still open");
  assert.strictEqual(Node.focused, field(t, "add"), "focus is back on the link that opened it");
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.box.pageLeaveHook("esc"), true, "nothing left above the page");
  // Picking closes it and clears the flag too, and so does Cancel.
  const u = cloudPage();
  await u.box.pfvShow("aws-ops");
  clickBtn(blockOf(u, "access"), "+ Add access");
  optBtn(u, "access", "Website").click();
  assert.strictEqual(u.run("pfvState").picker, "");
  field(u, "domain:2").value = "api.example.net"; field(u, "domain:2").oninput();
  clickBtn(blockOf(u, "access"), "+ Add access");
  assert.strictEqual(u.run("pfvState").picker, "access", "the block's own + Add opens it again, its change kept");
  assert.strictEqual(field(u, "domain:2").value, "api.example.net");
  const w = cloudPage();
  await w.box.pfvShow("aws-ops");
  clickBtn(blockOf(w, "access"), "+ Add access");
  clickBtn(blockOf(w, "access"), "Cancel");
  assert.strictEqual(w.run("pfvState").picker, "");
});

test("Esc with the Workspace dropdown open lets the dropdown close and the page stays", async () => {
  const t = page();
  const picker = await openWs(t);
  picker.open();
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(picker.isOpen(), false, "its list is closed");
  assert.strictEqual(t.run("pfvState").openBlock, "folder");
});

test("Esc with a drawer or a question open never leaves the page", async () => {
  const t = page();
  const asked = recordAsks(t, true);
  await dirtyAgent(t);
  t.run("pfvState").drawer = true;
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  t.run("pfvState").drawer = false;
  t.els["ask-modal"] = { open: true };
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.run("pfvState").pending, true);
});

test("the Esc layer for a picker is read from the open blocks, so it cannot disagree with them", async () => {
  const t = cloudPage();
  const asked = recordAsks(t, false);
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  // A second block is open (a refused save opens one on top of the first) and its picker (More settings' + Add secret) is open too.
  t.box.pfvOpenRepair("more");
  t.box.pfvRender();
  assert.strictEqual(t.box.pfvOpenPicker("more"), true);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-pick").length, 2, "two choices are open");
  // Closing one by its own link leaves the other open, and the layer says so (a single flag would have said none).
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-pick").length, 1);
  assert.strictEqual(t.run("pfvState").picker, "more");
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  // Esc does not go to the page while any is open, and closes whatever is left.
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-pick").length, 0);
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  // Both open again: one Esc closes both, and the page still stays for it.
  t.box.pfvOpenPicker("access");
  t.box.pfvOpenPicker("more");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  // A block that goes takes its picker with it: nothing is left claiming the layer.
  t.box.pfvOpenPicker("access");
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  clickBtn(blockOf(t, "access"), "Cancel");
  assert.strictEqual(t.run("pfvState").picker, "");
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  assert.strictEqual(asked.length, 0);
  // Dropping every edit does the same, and the page's leave answers for the page again.
  t.box.pfvOpenPicker("access");
  t.box.pfvDropEdits();
  assert.strictEqual(t.box.pfvEscTarget(), "page");
});

test("a forced close (the window crossed to a phone) ends the edit through pfvDropEdits without asking, and keeps what was typed", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  const picker = await openWs(t);
  picker.pick("/home/you/other-folder");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(t.box.pageLeaveHook("force"), true);
  assert.strictEqual(asked.length, 0, "never asked");
  assert.strictEqual(picker.destroyed, true, "the folder picker's listeners are released");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), [], "the live state has no edit left");
  assert.deepStrictEqual([t.run("pfvState").pending, t.run("pfvState").openBlock], [false, ""]);
  // What was typed is kept, beside the page: the profile, the profile as the edit was made against, the block that was open, and per
  // block only what redraws the typed form. Nothing of the page it came from (nodes, listeners, pickers, refusals).
  const k = keptOf(t);
  assert.deepStrictEqual([k.name, k.doc.rev, k.openBlock], ["aws-ops", "r1", "folder"]);
  assert.deepStrictEqual(k.edits.map((e) => e.id), ["folder"]);
  assert.deepStrictEqual(Object.keys(k.edits[0]).sort(), ["id", "init", "repair", "ui", "values"]);
  assert.strictEqual(k.edits[0].values.folder, "/home/you/other-folder");
  assert.strictEqual(k.edits[0].repair, false);
  // So reopening Settings on another tab and pressing Esc asks nothing about a profile that is not on screen.
  assert.strictEqual(t.box.pageLeaveHook("esc"), true);
  assert.strictEqual(t.box.pfvTabLeave("creds"), true);
  assert.strictEqual(asked.length, 0);
  // The read view is what comes back.
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  // On a phone's modal the hook is inert for "force" too: it drops nothing and keeps nothing.
  const m = page();
  await dirtyAgent(m);
  m.els["settings-modal"].classList.remove("as-page");
  assert.strictEqual(m.box.pageLeaveHook("force"), true);
  assert.strictEqual(m.run("pfvState").pending, true, "it drops nothing there");
  assert.deepStrictEqual(Object.keys(m.run("pfvState").edits), ["more"]);
  assert.strictEqual(keptOf(m), null, "and keeps nothing");
});

// --- R43 (b): a forced close keeps what was typed, for when that profile opens on the desktop page again -------------------

test("a kept edit comes back when that profile opens on the desktop page again: typed values, dirty, in edit mode, asking before it is left", async () => {
  const t = page();
  const asked = recordAsks(t, false);
  await dirtyAgent(t);
  t.box.pageLeaveHook("force");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0, "the page closed as the read view");
  // Reopening Settings > Profiles shows the profile it was on: pfvShow() with no name.
  await t.box.pfvShow();
  const st = t.run("pfvState");
  assert.strictEqual(st.name, "aws-ops");
  assert.deepStrictEqual(Object.keys(st.edits), ["more"]);
  assert.deepStrictEqual([st.openBlock, st.pending], ["more", true]);
  assert.ok(blockOf(t, "more").className.includes("pfv-editing"), "the block is a form again");
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5", "with exactly what was typed");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-st-dirty"), ["Unsaved changes"], "the block says so");
  assert.strictEqual(unsavedNote(t).hidden, false, "and so does the header");
  assert.strictEqual(byText(blockOf(t, "more"), "button", "Discard").length, 1);
  assert.strictEqual(t.run("pfvKept"), null, "it came back once: nothing is kept any more");
  assert.strictEqual(t.box.puts.length, 0, "coming back writes nothing");
  // It is an unsaved edit like any other: leaving asks.
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), false);
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(asked[0].title, "Discard unsaved changes?");
  // A second forced close keeps it again, and a Discard on the restored edit ends it for good.
  t.box.pageLeaveHook("force");
  assert.strictEqual(keptOf(t).edits[0].values.options.model, "claude-sonnet-5");
  await t.box.pfvShow();
  recordAsks(t, true);
  assert.strictEqual(await t.box.pfvLeaveGuard("leave"), true);
  assert.strictEqual(t.run("pfvKept"), null);
  await t.box.pfvShow();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), [], "discarded: the next open is the read view");
});

test("a kept edit is saved against the profile it was typed on, so a profile changed elsewhere meanwhile refuses it as stale", async () => {
  const t = page();
  await dirtyAgent(t);
  t.box.pageLeaveHook("force");
  // Somebody saved the profile while Settings was closed.
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { rev: "r9", options: { model: "claude-opus-5", effort: "high" } });
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvState").doc.rev, "r1", "the page holds the profile the edit was made against, not a copy newer than it");
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].rev, "r1", "the save carries the revision the edit began at");
  assert.strictEqual(t.box.puts[0].options.model, "claude-sonnet-5");
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-top-err"), ["This project changed elsewhere Reload"], "the existing stale path, never a silent overwrite");
  await clickBtn(blockOf(t, "more"), "Reload");
  assert.strictEqual(t.run("pfvState").doc.rev, "r9");
  assert.strictEqual(t.run("pfvState").pending, false);
  // Unchanged elsewhere, the same restore saves.
  const u = page();
  await dirtyAgent(u);
  u.box.pageLeaveHook("force");
  await u.box.pfvShow();
  assert.strictEqual(await clickBtn(blockOf(u, "more"), "Save"), true);
  assert.strictEqual(u.box.puts[0].rev, "r1");
  assert.strictEqual(u.box.puts[0].options.model, "claude-sonnet-5");
  assert.strictEqual(u.run("pfvState").pending, false);
});

test("a clean open block is not kept; neither is anything when the page was never edited", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  t.box.pageLeaveHook("force");
  assert.strictEqual(keptOf(t), null, "no block open");
  const u = page();
  await openWs(u);
  assert.strictEqual(u.run("pfvState").pending, false);
  u.box.pageLeaveHook("force");
  assert.strictEqual(keptOf(u), null, "an open editor that holds no change is dropped as before");
  await u.box.pfvShow();
  assert.deepStrictEqual(Object.keys(u.run("pfvState").edits), []);
  // A change typed and typed back is no change either.
  const w = page();
  await openWs(w);
  lastPicker(w).pick("/home/you/other-folder");
  lastPicker(w).pick("/home/you/work/payments-api");
  assert.strictEqual(w.run("pfvState").pending, false);
  w.box.pageLeaveHook("force");
  assert.strictEqual(keptOf(w), null);
});

test("a nav click on the profile the edit was kept for brings it back too; another profile does not, and the edit waits for its own", async () => {
  const t = page();
  recordAsks(t, true);
  await dirtyAgent(t);
  t.box.pageLeaveHook("force");
  t.box.pfvRenderNav();
  // Another profile first: shown as it is, the kept edit untouched.
  nav(t, "runbook-host").click();
  await settle();
  await settle();
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
  assert.deepStrictEqual(titles(t.els["pfv-in"]), ["runbook-host"]);
  assert.strictEqual(keptOf(t).name, "aws-ops", "still kept");
  // Reopening Settings shows runbook-host (the one on screen): that does not restore aws-ops's edit onto it.
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvState").name, "runbook-host");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.strictEqual(keptOf(t).name, "aws-ops");
  // Its own nav row: the edit is back.
  nav(t, "aws-ops").click();
  await settle();
  await settle();
  const st = t.run("pfvState");
  assert.strictEqual(st.name, "aws-ops");
  assert.deepStrictEqual([st.openBlock, st.pending], ["more", true]);
  assert.strictEqual(field(t, "options.model").value, "claude-sonnet-5");
  assert.strictEqual(st.doc.rev, "r1");
  assert.strictEqual(t.run("pfvKept"), null);
});

test("a kept edit of a profile that is gone is dropped; a read that fails for another reason keeps it for the next open", async () => {
  const t = page();
  await dirtyAgent(t);
  t.box.pageLeaveHook("force");
  t.box.getFail = apiErr(404, { error: "no such profile" });
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvKept"), null, "the profile is gone: what was typed has nowhere to go");
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  t.box.getFail = null;
  await t.box.pfvShow();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), [], "and it does not come back later");
  // The list has stopped naming it (deleted elsewhere, and the page's list knows): dropped too, and the next profile shows.
  const v = page();
  await dirtyAgent(v);
  v.box.pageLeaveHook("force");
  v.box.profiles = v.box.profiles.filter((p) => p.name !== "aws-ops");
  await v.box.pfvShow();
  assert.strictEqual(v.run("pfvKept"), null);
  assert.notStrictEqual(v.run("pfvState").name, "aws-ops");
  assert.deepStrictEqual(Object.keys(v.run("pfvState").edits), []);
  const u = page();
  await dirtyAgent(u);
  u.box.pageLeaveHook("force");
  u.box.getFail = new Error("offline");
  await u.box.pfvShow();
  assert.strictEqual(keptOf(u).name, "aws-ops", "an offline read says nothing about the profile");
  assert.deepStrictEqual(Object.keys(u.run("pfvState").edits), []);
  u.box.getFail = null;
  await u.box.pfvShow();
  assert.deepStrictEqual(Object.keys(u.run("pfvState").edits), ["more"]);
  assert.strictEqual(field(u, "options.model").value, "claude-sonnet-5");
});

test("every open block is kept in the order it was opened, the open one still open, with pending rows and removals", async () => {
  const t = pickPage({ awscEntries: PICK_AWS.filter((e) => e.name !== "staging-read") });
  await t.box.pfvShow("aws-ops");
  // The Remove link of a row the instance no longer defines: the block opens with that row removed (pending); then a token is added.
  byText(readLine(t, "AWS staging-read"), "button", "Remove")[0].click();
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(t.run("pfvState").picker, "access");
  optBtn(t, "access", "pagerduty").click();
  // A refused save opens another block on top: it holds no change itself.
  t.box.pfvOpenRepair("more");
  t.box.pfvRender();
  t.run("pfvState").openBlock = "access";
  t.box.pageLeaveHook("force");
  const k = keptOf(t);
  assert.deepStrictEqual(k.edits.map((e) => e.id), ["access", "more"]);
  assert.deepStrictEqual(k.edits.map((e) => e.repair), [false, true]);
  assert.strictEqual(k.openBlock, "access");
  assert.strictEqual(k.edits[0].values.aws.find((e) => e.name === "staging-read").removed, true);
  assert.strictEqual(k.edits[0].values.tokens.find((e) => e.name === "pagerduty").fresh, true);
  assert.ok(k.edits[0].ui.picker === undefined && k.edits[0].ui.pickNodes === undefined, "no picker, no node");
  await t.box.pfvShow();
  const st = t.run("pfvState");
  assert.deepStrictEqual(Object.keys(st.edits), ["access", "more"]);
  assert.strictEqual(st.openBlock, "access");
  assert.strictEqual(st.pending, true);
  assert.ok(rowFor(t, "access", "AWS", "staging-read").className.includes("pfv-removed"), "the removal is still pending");
  assert.ok(rowFor(t, "access", "Token", "pagerduty"), "and so is the added token");
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"));
  assert.strictEqual(st.picker, "", "an open picker is not brought back");
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  assert.strictEqual(t.box.puts.length, 0);
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["prod-read"], "and it saves as typed");
  assert.ok(t.box.puts[0].tokens.includes("pagerduty"));
});

test("the typed text of each editor outlives a forced close: the other command, the copy's fields, the folder's text, the permission rows", async () => {
  // More settings' Agent part: Other command... typed "mycmd", then claude again: the text waits behind the select for the way back.
  const a = page();
  await dirtyAgent(a);
  pickBin(a, "__other__");
  typeInto(field(a, "bin-text"), "mycmd");
  pickBin(a, "claude");
  assert.strictEqual(a.run("pfvState").edits.more.values.bin, "claude");
  a.box.pageLeaveHook("force");
  const au = keptOf(a).edits[0].ui;
  assert.deepStrictEqual([au.binOther, au.otherText], [false, "mycmd"]);
  await a.box.pfvShow();
  assert.strictEqual(field(a, "bin").value, "claude");
  pickBin(a, "__other__");
  assert.strictEqual(field(a, "bin-text").value, "mycmd", "what was typed in Other is still there");
  // More settings' private-copy part: the copy's fields stashed while it works in the folder, what they were opened with (so a copy
  // and back is no change) and where the suggested copy folder is followed from.
  const w = page();
  await openCopy(w);
  pickMode(w, "copy");
  typeInto(field(w, "copy-dir"), "/home/you/box-clones/mine");
  typeInto(field(w, "share"), "README.md");
  pickMode(w, "folder");
  typeArgs(w, "--x");
  w.box.pageLeaveHook("force");
  const ws = keptOf(w).edits[0].ui;
  assert.deepStrictEqual(Object.keys(ws).sort(), ["autoDir", "binOther", "copyInit", "copyStash", "otherText"], "and no node, picker or input of the form");
  assert.strictEqual(ws.copyStash.copyDir, "/home/you/box-clones/mine");
  assert.strictEqual(ws.copyStash.shareText, "README.md");
  await w.box.pfvShow();
  pickMode(w, "copy");
  assert.strictEqual(field(w, "copy-dir").value, "/home/you/box-clones/mine", "the copy fields come back from the stash");
  assert.strictEqual(field(w, "share").value, "README.md");
  pickMode(w, "folder");
  assert.strictEqual(w.run("pfvState").edits.more.values.copyDir, "", "and the way back is the profile's own, as opened");
  // Folder: text a refused Save left in the folder field.
  const f = page();
  const pk = await openWs(f);
  pk.pick("/home/you/other-folder");
  lastPicker(f).opts.input.value = "half/typed";
  assert.strictEqual(await saveBlock(f, "folder"), false, "the folder field shows text that is not the folder");
  f.box.pageLeaveHook("force");
  assert.deepStrictEqual(keptOf(f).edits[0].ui, { typed: "half/typed" });
  await f.box.pfvShow();
  assert.strictEqual(field(f, "folder").value, "half/typed", "the refused text is still in the field");
  assert.strictEqual(f.run("pfvState").edits.folder.values.folder, "/home/you/other-folder");
  // Access: the permission rows that were folded open stay open.
  const c = cloudPage();
  await c.box.pfvShow("aws-ops");
  edit(c, "access");
  byText(blockOf(c, "access"), "button", "Customise")[0].click();
  tick(c, "gh:perm:contents", false);
  assert.strictEqual(c.run("pfvState").pending, true);
  c.box.pageLeaveHook("force");
  assert.deepStrictEqual(keptOf(c).edits[0].ui, { customise: true });
  await c.box.pfvShow();
  assert.strictEqual(field(c, "gh:perm:contents").checked, false, "the row is drawn, as it was left");
  assert.strictEqual(c.run("pfvState").edits.access.values.perms.contents, "off");
});

test("a restore does not land on a page that has closed again: the edit stays kept for the next desktop open", async () => {
  const t = page();
  const picker = await openWs(t);
  picker.pick("/home/you/other-folder");
  t.box.pageLeaveHook("force");
  assert.strictEqual(t.box.pickers.length, 1);
  // Settings opens again and its read is out; the window crosses to a phone before it lands.
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (p === "/api/profiles/aws-ops" && !(o && o.method)) await new Promise((r) => { release = r; }); return real(p, o); };
  const showing = t.box.pfvShow();
  await settle();
  t.box.pageLeaveHook("force");
  t.els["settings-modal"].classList.remove("as-page");
  release();
  await showing;
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), [], "no form was drawn on the closed page");
  assert.strictEqual(t.box.pickers.length, 1, "so no folder picker took listeners on it");
  assert.strictEqual(keptOf(t).name, "aws-ops", "and the edit was not used up");
  // The next time the desktop page is open it comes back.
  t.box.api = real;
  t.els["settings-modal"].classList.add("as-page");
  await t.box.pfvShow();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["folder"]);
  assert.strictEqual(field(t, "folder").value, "/home/you/other-folder");
  assert.strictEqual(t.run("pfvKept"), null);
});

test("what is restored is a copy: the dropped form's own objects cannot change it afterwards", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  typeInto(field(t, "copy-dir"), "/home/you/box-clones/mine");
  pickMode(t, "folder");
  typeArgs(t, "--x");
  // The objects the form held, as a late callback of the dropped form could still reach them.
  const rec = t.run("pfvState").edits.more;
  const [values, stash, init] = [rec.values, rec.ui.copyStash, rec.ui.copyInit];
  assert.ok(stash && init, "the editor has both to keep");
  t.box.pageLeaveHook("force");
  values.folder = "/tampered";
  values.argsText = "tampered";
  stash.copyDir = "/tampered";
  init.copyDir = "/tampered";
  await t.box.pfvShow();
  const back = t.run("pfvState").edits.more;
  assert.strictEqual(back.values.folder, "/home/you/work/payments-api");
  assert.strictEqual(back.values.argsText, "--x");
  assert.strictEqual(back.ui.copyStash.copyDir, "/home/you/box-clones/mine");
  assert.strictEqual(back.ui.copyInit.copyDir, "");
  assert.notStrictEqual(back.values, values);
});

test("the New profile page is not kept by a forced close: its record is the page", async () => {
  const t = await newPage();
  pickFolder(t, "/home/you/code/scratch");
  assert.strictEqual(t.run("pfvState").page, "new");
  t.box.pageLeaveHook("force");
  assert.strictEqual(t.run("pfvKept"), null);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.strictEqual(t.run("pfvState").page, "");
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvState").page, "");
  assert.strictEqual(byCls(t.els["pfv-in"], "pfv-editing").length, 0);
});

test("an edit whose save goes through while the window crosses to a phone does not come back", async () => {
  const t = page();
  await dirtyAgent(t);
  let release;
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "PUT") await new Promise((r) => { release = r; }); return real(p, o); };
  const saving = clickBtn(blockOf(t, "more"), "Save");
  await settle();
  t.box.pageLeaveHook("force");
  assert.strictEqual(keptOf(t).name, "aws-ops", "kept while its fate is unknown");
  release();
  assert.strictEqual(await saving, true);
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.run("pfvKept"), null, "it was written: it must not return as an unsaved edit");
  await t.box.pfvShow();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
});

// --- Task 11 slice gate: the edit blocks as the mockup draws them -------------------------------------------------------

test("GitHub permissions are listed writable first, in the mockup's order; Repos is a one-line input", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.strictEqual(field(t, "gh:0:repos").tag, "input", "one line, not a textarea");
  assert.strictEqual(field(t, "gh:0:repos").getAttribute("placeholder"), "payments-api, runbooks");
  clickBtn(blockOf(t, "access"), "Customise");
  const rows = byCls(blockOf(t, "access"), "pfv-perm");
  assert.deepStrictEqual(rows.map((r) => texts(r, "pfv-check-t")[0]), ["contents", "pull requests", "issues", "metadata", "actions", "checks", "statuses"]);
  assert.deepStrictEqual(rows.map((r) => byCls(r, "pfv-seg").length), [1, 1, 1, 0, 0, 0, 0], "the three that can be written come first, each with its Read/Write control");
  // A comma list is still what is sent.
  typeInto(field(t, "gh:0:repos"), "payments-api, runbooks");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].github.owners[0].repos, ["payments-api", "runbooks"]);
});

// --- Choose from GitHub and the install link (pfv-cloud.js, profilepage.js) ---------------------------------------------------

const INSTALL = "https://github.com/apps/acme-app/installations/new";
const flush = () => new Promise((r) => setImmediate(r));
// A page whose "Choose from GitHub" is answered by `answer(path, body)`; the asks are in t.asks.
const pickerPage = async (answer, doc) => {
  const t = cloudPage({}, doc);
  const real = t.box.api;
  t.asks = [];
  t.box.api = async (p, o) => {
    if (/^\/api\/credentials\/github-apps\//.test(p)) {
      t.asks.push([p, (o && o.method) || "GET", JSON.parse(o.body)]);
      return answer(p, JSON.parse(o.body));
    }
    return real(p, o);
  };
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  return t;
};
const ghBox = (t) => byCls(blockOf(t, "access"), "pfv-ghpick")[0];
const choose = async (t) => { clickBtn(ghBox(t), "Choose from GitHub"); await flush(); };
const repoTicks = (t) => byCls(ghBox(t), "pfv-check").map((l) => [texts(l, "pfv-check-t")[0], l.all((n) => n.tag === "input")[0].checked]);

test("Choose from GitHub: an App owner lists the installation's repositories, ticks what the field names, and ticking edits the field", async () => {
  const t = await pickerPage(() => ({ repos: ["payments-api", "runbooks", "web"], truncated: false }));
  assert.strictEqual(byText(ghBox(t), "button", "Choose from GitHub")[0].className, "btn btn-ghost btn-sm");
  await choose(t);
  assert.deepStrictEqual(t.asks, [["/api/credentials/github-apps/acme-app/repos", "POST", { owner: "culiops" }]]);
  assert.deepStrictEqual(repoTicks(t), [["payments-api", true], ["runbooks", false], ["web", false]]);
  assert.strictEqual(byCls(ghBox(t), "pfv-ctl").length, 0, "12 names or fewer: no filter");
  const tickRepo = (name, on) => { const cb = field(t, "gh:0:repo:" + name); cb.checked = on; cb.onchange(); };
  tickRepo("web", true);
  assert.strictEqual(field(t, "gh:0:repos").value, "payments-api, web");
  assert.deepStrictEqual(repoTicks(t), [["payments-api", true], ["runbooks", false], ["web", true]]);
  tickRepo("payments-api", false);
  assert.strictEqual(field(t, "gh:0:repos").value, "web");
  assert.strictEqual(unsavedNote(t).hidden, false);
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual(t.box.puts[0].github.owners[0].repos, ["web"]);
});

test("Choose from GitHub: names typed that the App does not list stay in the field", async () => {
  const t = await pickerPage(() => ({ repos: ["a", "b"], truncated: false }));
  typeInto(field(t, "gh:0:repos"), "docs, A");
  await choose(t);
  assert.deepStrictEqual(repoTicks(t), [["a", true], ["b", false]]);
  const cb = field(t, "gh:0:repo:b");
  cb.checked = true;
  cb.onchange();
  assert.strictEqual(field(t, "gh:0:repos").value, "docs, A, b");
});

test("Choose from GitHub: no owner typed says so and asks nothing; no repositories, a truncated list and a failure are said in words", async () => {
  let answer = () => ({ repos: [], truncated: false });
  const t = await pickerPage((p, b) => answer(p, b));
  typeInto(field(t, "gh:0:owner"), "  ");
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["Type the org or user first."]);
  assert.strictEqual(t.asks.length, 0);
  typeInto(field(t, "gh:0:owner"), "-bad");
  await choose(t);
  assert.strictEqual(t.asks.length, 0, "not a GitHub login");
  typeInto(field(t, "gh:0:owner"), "acme");
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), [], "another owner: the hint about the old one is gone");
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["The App's installation on acme has no repositories."]);
  answer = () => ({ repos: ["x"], truncated: true });
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["Showing the first 1000 repositories."]);
  answer = () => { throw apiErr(502, { error: "could not list the repositories on GitHub; try again" }); };
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["could not list the repositories on GitHub; try again"]);
  assert.strictEqual(byText(ghBox(t), "a", "Install on GitHub").length, 0);
});

test("Choose from GitHub: the ask shows Reading... while it waits, and the list is dropped when the owner or the login changes", async () => {
  let release;
  const t = await pickerPage(() => new Promise((r) => { release = () => r({ repos: ["x"], truncated: false }); }));
  clickBtn(ghBox(t), "Choose from GitHub");
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["Reading the App's repositories…"]);
  clickBtn(ghBox(t), "Choose from GitHub");
  assert.strictEqual(t.asks.length, 1, "one ask at a time");
  release();
  await flush();
  assert.deepStrictEqual(repoTicks(t), [["x", false]]);
  typeInto(field(t, "gh:0:owner"), "other");
  assert.deepStrictEqual(repoTicks(t), [], "another owner: the list is gone");
  assert.strictEqual(byText(ghBox(t), "button", "Choose from GitHub").length, 1);
  typeInto(field(t, "gh:0:owner"), "culiops");
  await choose(t);
  assert.strictEqual(repoTicks(t).length, 0, "still waiting on the second ask");
  field(t, "gh:0:pick").value = "token:gh-pat";
  field(t, "gh:0:pick").onchange();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-ghpick").length, 0, "a token owner has no picker");
  release();
  await flush();
  assert.strictEqual(byCls(blockOf(t, "access"), "pfv-ghpick").length, 0);
});

test("Choose from GitHub: a long list gets a filter and shows at most 50 names", async () => {
  const names = Array.from({ length: 60 }, (_, i) => "Repo-" + i);
  const t = await pickerPage(() => ({ repos: names, truncated: false }));
  await choose(t);
  assert.strictEqual(repoTicks(t).length, 50);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["Showing the first 50 of 60. Filter to narrow the list."]);
  const f = field(t, "gh:0:repofilter");
  assert.strictEqual(f.getAttribute("placeholder"), "Filter");
  typeInto(f, "repo-5");
  assert.strictEqual(field(t, "gh:0:repofilter"), f, "typing in the filter does not draw the field again");
  assert.deepStrictEqual(repoTicks(t).map((r) => r[0]), ["Repo-5", "Repo-50", "Repo-51", "Repo-52", "Repo-53", "Repo-54", "Repo-55", "Repo-56", "Repo-57", "Repo-58", "Repo-59"]);
  typeInto(f, "zzz");
  assert.deepStrictEqual(texts(ghBox(t), "pfv-hint"), ["No repository matches."]);
});

test("Choose from GitHub: a failure with no HTTP status says a fixed sentence, not the browser's own words", async () => {
  let fail = () => { throw new TypeError("Failed to fetch"); };
  const t = await pickerPage(() => fail());
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["Could not read the App's repositories."]);
  fail = () => { throw Object.assign(new Error("signal timed out"), { name: "TimeoutError" }); };
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["Could not read the App's repositories."]);
  fail = () => { throw apiErr(429, { error: "too many repository reads; try again in a minute" }); };
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["too many repository reads; try again in a minute"], "a host sentence still shows");
});

test("Choose from GitHub: an App that is not installed says so and links the install page, only when the link has that shape", async () => {
  let url = INSTALL;
  const t = await pickerPage(() => { throw apiErr(404, { error: "x", code: "not_installed", install_url: url }); });
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr")[0], "The GitHub App is not installed on culiops. Install on GitHub");
  const a = byText(ghBox(t), "a", "Install on GitHub")[0];
  assert.strictEqual(a.href, INSTALL);
  assert.strictEqual(a.target, "_blank");
  assert.strictEqual(a.rel, "noopener noreferrer");
  assert.strictEqual(a.className, "lnk");
  url = "javascript:alert(1)";
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["The GitHub App is not installed on culiops."]);
  assert.strictEqual(byText(ghBox(t), "a", "Install on GitHub").length, 0);
});

test("a save refused because the App is not installed says so under the owner and links the install page", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  t.box.putFail = apiErr(400, { error: "the GitHub App \"acme-app\" is not installed on culiops; install it at " + INSTALL + ", then save again", code: "github_not_installed", field: "github.owners[0].owner", owner: "culiops", install_url: INSTALL });
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["The GitHub App is not installed on culiops; install it, then save again. Install on GitHub"]);
  const a = byText(blockOf(t, "access"), "a", "Install on GitHub");
  assert.strictEqual(a.length, 1);
  assert.strictEqual(a[0].href, INSTALL);
  assert.strictEqual(a[0].rel, "noopener noreferrer");
  assert.ok(field(t, "gh:0:owner").className.includes("pfv-bad"));
  typeInto(field(t, "gh:0:owner"), "culiops2");
  assert.strictEqual(texts(blockOf(t, "access"), "pfv-ferr").join(""), "", "typing over the owner takes the refusal and its link away");
  assert.strictEqual(byText(blockOf(t, "access"), "a", "Install on GitHub").length, 0);
});

test("a refused save after a not-installed answer from Choose from GitHub shows the fact once, at the owner field with its link", async () => {
  const t = await pickerPage(() => { throw apiErr(404, { error: "x", code: "not_installed", install_url: INSTALL }); });
  await choose(t);
  assert.deepStrictEqual(texts(ghBox(t), "pfv-ferr"), ["The GitHub App is not installed on culiops. Install on GitHub"], "before the save the picker says it");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  t.box.putFail = apiErr(400, { error: "x", code: "github_not_installed", field: "github.owners[0].owner", owner: "culiops", install_url: INSTALL });
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["The GitHub App is not installed on culiops; install it, then save again. Install on GitHub"]);
  assert.strictEqual(byText(blockOf(t, "access"), "a", "Install on GitHub").length, 1);
  assert.strictEqual(texts(ghBox(t), "pfv-ferr").length, 0, "the picker does not say it again");
  assert.strictEqual(byText(ghBox(t), "button", "Choose from GitHub").length, 1, "the button stays");
  // A picker failure the save does not repeat is still shown.
  const u = await pickerPage(() => { throw apiErr(502, { error: "could not list the repositories on GitHub; try again" }); });
  await choose(u);
  byText(rowFor(u, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  u.box.putFail = apiErr(400, { error: "x", code: "github_not_installed", field: "github.owners[0].owner", owner: "culiops", install_url: INSTALL });
  await saveBlock(u, "access");
  assert.strictEqual(texts(blockOf(u, "access"), "pfv-ferr").length, 2, "a different message is not a repeat");
});

test("a refused save with an install link that is not the App page's shows the sentence and no link", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  t.box.putFail = apiErr(400, { error: "x", code: "github_not_installed", field: "github.owners[0].owner", owner: "culiops", install_url: "https://github.com.evil/apps/a/installations/new" });
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-ferr"), ["The GitHub App is not installed on culiops; install it, then save again."]);
  assert.strictEqual(byText(blockOf(t, "access"), "a", "Install on GitHub").length, 0);
});

test("Effort not set says who decides, until one is lit", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  edit(t, "more");
  const hints = () => texts(blockOf(t, "more"), "pfv-hint");
  assert.ok(hints().includes("Not set: Claude Code decides."), "no effort stored: the line is under the control");
  const lit = field(t, "options.effort");
  assert.strictEqual(lit.parent.children[lit.parent.children.indexOf(lit) + 1].textContent, "Not set: Claude Code decides.", "right under it");
  lit.children.find((b) => b.dataset.segvalue === "high").click();
  assert.ok(!hints().includes("Not set: Claude Code decides."), "gone once an effort is picked");
  // A profile that has one never shows it.
  const set = page();
  await set.box.pfvShow("aws-ops");
  edit(set, "more");
  assert.ok(!texts(blockOf(set, "more"), "pfv-hint").includes("Not set: Claude Code decides."));
  // The login, and its Manage link, are the Claude login block's.
  assert.deepStrictEqual(byText(blockOf(set, "more"), "button", "Manage").length, 0);
});

test("More settings keeps its label while editing, with its parts under headings, no chevron, the form beside it", async () => {
  for (const doc of [{}, { args: ["--verbose"], env: { LOG_LEVEL: "debug" } }]) {
    const t = page();
    await openAdv(t, "aws-ops", doc);
    const adv = advOf(t);
    assert.ok(adv.className.includes("pfv-editing"));
    const label = byCls(adv, "pfv-label")[0];
    assert.strictEqual(labelName(label), "More settings");
    assert.strictEqual(label.className, "pfv-label", "the same label as every block");
    assert.deepStrictEqual(texts(adv, "pfv-msec-h"), ["Agent", "Private copy", "Advanced"]);
    assert.strictEqual(adv.all((n) => n.tag === "svg").length, 0, "no chevron: nothing folds");
    assert.strictEqual(byCls(adv, "pfv-fold").length, 0);
  }
});

test("a failed save focuses the first invalid field and marks it aria-invalid, pointing at its words; fixing it clears both", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "Folder").click();
  const input = () => field(t, "folder:1");
  typeInto(input(), "home/you/runbooks");
  assert.strictEqual(input().getAttribute("aria-invalid"), null, "nothing is wrong until Save says so");
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.strictEqual(Node.focused, input(), "focus is on the field, not on Save");
  assert.strictEqual(input().getAttribute("aria-invalid"), "true");
  const words = byCls(blockOf(t, "access"), "pfv-ferr")[0];
  assert.ok(words.id, "the words have an id");
  assert.strictEqual(input().getAttribute("aria-describedby"), words.id);
  typeInto(input(), "/home/you/runbooks");
  assert.strictEqual(input().getAttribute("aria-invalid"), null);
  assert.strictEqual(input().getAttribute("aria-describedby"), null);
  assert.strictEqual(await saveBlock(t, "access"), true);
});

test("a refusal from the server focuses its field too: an input, a segmented control, a stored row's Remove", async () => {
  // Workspace: an input under the picker; the focus must not open the folder dropdown.
  const w = page();
  await openWs(w);
  w.box.putFail = apiErr(400, { error: 'profile "aws-ops": default working dir cannot be contained: it is your home', field: "default_cwd" });
  lastPicker(w).pick("/home/you");
  assert.strictEqual(await clickBtn(blockOf(w, "folder"), "Save"), false);
  assert.strictEqual(Node.focused, field(w, "folder"));
  assert.strictEqual(field(w, "folder").getAttribute("aria-invalid"), "true");
  assert.strictEqual(field(w, "folder").getAttribute("aria-describedby"), byCls(blockOf(w, "folder"), "pfv-ferr")[0].id);
  assert.strictEqual(lastPicker(w).opened, 0, "a focus the page moved is not a request for the dropdown");
  // Agent: a segmented control is not focusable, its lit button is.
  const a = page();
  await a.box.pfvShow("aws-ops");
  edit(a, "more");
  pickModel(a, "claude-sonnet-5");
  a.box.putFail = apiErr(400, { error: 'profile "aws-ops": options.effort: "high" is not one of the allowed values', field: "options.effort" });
  assert.strictEqual(await clickBtn(blockOf(a, "more"), "Save"), false);
  const seg = field(a, "options.effort");
  assert.strictEqual(Node.focused.textContent, "high");
  assert.ok(seg.contains(Node.focused), "the lit button of the control the refusal is under");
  assert.strictEqual(seg.getAttribute("aria-invalid"), "true");
  // A refusal that names a stored row (a folder that is gone) has no input: the row's Remove is read with it and focused.
  const r = cloudPage();
  await r.box.pfvShow("aws-ops");
  edit(r, "access");
  clickBtn(blockOf(r, "access"), "+ Add access");
  optBtn(r, "access", "Website").click();
  typeInto(field(r, "domain:2"), "ok.example.com");
  r.box.putFail = gone400();
  assert.strictEqual(await saveBlock(r, "access"), false);
  const row = rowFor(r, "access", "Folder", "/home/you/other-repo/docs");
  const rm = byText(row, "button", "Remove")[0];
  assert.strictEqual(Node.focused, rm);
  assert.strictEqual(rm.getAttribute("aria-describedby"), byCls(row, "pfv-ferr")[0].id);
  assert.strictEqual(rm.getAttribute("aria-invalid"), null, "a button is not an invalid field");
});

test("a variable's refusal focuses the row that is wrong, not the first row, and typing clears it", async () => {
  const t = page();
  await openAdv(t, "aws-ops");
  clickBtn(advOf(t), "+ Add variable");
  typeRow(envRowsOf(t)[0], "OK_ONE", "1");
  clickBtn(advOf(t), "+ Add variable");
  typeRow(envRowsOf(t)[1], "1BAD", "x");
  assert.strictEqual(await clickBtn(advOf(t), "Save"), false);
  const bad = () => rowName(envRowsOf(t)[1]);
  assert.strictEqual(Node.focused, bad(), "the second row is the one that is wrong");
  assert.strictEqual(bad().getAttribute("aria-invalid"), "true");
  assert.strictEqual(bad().getAttribute("aria-describedby"), byCls(advOf(t), "pfv-ferr")[0].id);
  assert.strictEqual(rowName(envRowsOf(t)[0]).getAttribute("aria-invalid"), null);
  typeRow(envRowsOf(t)[1], "GOOD", "x");
  assert.strictEqual(bad().getAttribute("aria-invalid"), null);
  assert.strictEqual(bad().getAttribute("aria-describedby"), null);
});

// --- Task 11 gate fix, round 1: a refusal about the permission set puts focus on a control, never on a div ---------------

const untickAll = (t) => { for (const k of ["actions", "checks", "contents", "pull_requests", "issues", "metadata", "statuses"]) if (field(t, "gh:perm:" + k)) tick(t, "gh:perm:" + k, false); };
const SET_WORDS = "GitHub: tick at least one permission, or the agent gets none.";

test("an empty GitHub permission set focuses the first permission checkbox", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "Customise");
  untickAll(t);
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.strictEqual(t.box.puts.length, 0);
  const words = byCls(blockOf(t, "access"), "pfv-ferr")[0];
  assert.strictEqual(words.textContent, SET_WORDS);
  const first = field(t, "gh:perm:contents");
  assert.strictEqual(Node.focused, first, "focus is on the first permission, in the order the list shows");
  assert.strictEqual(first.getAttribute("aria-invalid"), "true");
  assert.strictEqual(first.getAttribute("aria-describedby"), words.id);
  const group = byCls(blockOf(t, "access"), "pfv-perms")[0];
  assert.strictEqual(group.getAttribute("aria-invalid"), null, "the div is not the field: the checkbox that holds the focus is");
  tick(t, "gh:perm:contents", true);
  assert.strictEqual(field(t, "gh:perm:contents").getAttribute("aria-invalid"), null);
  assert.strictEqual(field(t, "gh:perm:contents").getAttribute("aria-describedby"), null);
  // Folded away, the Customise link stands in for the checkboxes: described, and it takes the focus.
  untickAll(t);
  clickBtn(blockOf(t, "access"), "Customise");
  assert.strictEqual(field(t, "gh:perm:contents"), undefined, "folded");
  assert.strictEqual(await saveBlock(t, "access"), false);
  const cust = byText(blockOf(t, "access"), "button", "Customise")[0];
  assert.strictEqual(Node.focused, cust);
  assert.strictEqual(cust.getAttribute("aria-describedby"), byCls(blockOf(t, "access"), "pfv-ferr")[0].id);
  assert.strictEqual(cust.getAttribute("aria-invalid"), null, "a link is not an invalid field");
});

test("a server refusal about the permission set focuses the first permission checkbox too, not the body", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  clickBtn(blockOf(t, "access"), "Customise");
  byText(rowFor(t, "access", "AWS", "staging-read"), "button", "Remove")[0].click();
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": github.permissions: nothing is ticked', field: "github.permissions" });
  assert.strictEqual(await saveBlock(t, "access"), false);
  assert.strictEqual(t.box.puts.length, 1, "this one reached the server");
  const words = byCls(blockOf(t, "access"), "pfv-ferr")[0];
  assert.ok(words, "the refusal is under Permissions");
  const first = field(t, "gh:perm:contents");
  assert.strictEqual(Node.focused, first, "the page was drawn again: focus is on the new checkbox, not lost with the old Save");
  assert.strictEqual(first.getAttribute("aria-invalid"), "true");
  assert.strictEqual(first.getAttribute("aria-describedby"), words.id);
});

test("pfvFocusInvalid is a success only when the focus landed, and tries the next marked control otherwise", () => {
  const t = page();
  const mk = (tag, over) => Object.assign(t.box.document.createElement(tag), over);
  const gone = mk("button", { disabled: true });
  const plain = mk("div");
  const input = mk("input");
  const inner = mk("div");
  const innerBtn = mk("button");
  inner.append(innerBtn);
  Node.focused = null;
  assert.strictEqual(t.box.pfvFocusInvalid({ ui: {}, invalid: [gone, plain, input] }), true);
  assert.strictEqual(Node.focused, input, "a disabled control and a div took nothing: the input did");
  assert.strictEqual(t.box.pfvFocusInvalid({ ui: {}, invalid: [inner] }), true);
  assert.strictEqual(Node.focused, innerBtn, "a group gives its first control");
  Node.focused = null;
  assert.strictEqual(t.box.pfvFocusInvalid({ ui: {}, invalid: [gone, plain] }), false);
  assert.strictEqual(Node.focused, null);
  assert.strictEqual(t.box.pfvFocusInvalid({ ui: {}, invalid: [] }), false);
});

// --- New profile, the created state and Duplicate (spec 5.2, 5.8; pfv-new.js) ---------------------------------------------------

const rootOf = (t) => t.els["pfv-in"];
const newPage = async (over) => { const t = page(over); await t.box.pfvShow("aws-ops"); await t.box.pfvNew(); return t; };
// What a click on a tier card does: focus moves to it, it becomes checked, its change handler runs.
const pickTier = (t, which) => { const r = field(t, "tier-" + which); r.focus(); r.checked = true; r.onchange(); };
const typeName = (t, v) => typeInto(field(t, "name"), v);
const nameErr = (t) => texts(field(t, "name").parent, "pfv-ferr");
const wsErr = (t) => texts(field(t, "folder").parent, "pfv-ferr");
const btn = (t, label) => byText(rootOf(t), "button", label)[0];
const POSTS = (t) => t.calls.filter((c) => c.startsWith("POST"));
// The ⋯ menu's Duplicate… of an editable profile, or the primary Duplicate of a config.json one (it has no menu).
const dupMenu = (t, label) => byText(rootOf(t), "button", label || "Duplicate…")[0];
const navAdd = (t) => byCls(t.els["pf-navlist"], "pfv-ni-add")[0];
const NO_DOCKER = { boxRuntime: "", boxUnavailableReason: "Docker is not installed" };
const nextBtn = (t, label) => byCls(rootOf(t), "pfv-next-btn").find((b) => texts(b, "pfv-next-t")[0] === label);
// aws-ops as the server has it: its stored profile holds what the list's row says it binds (the shared fixture's stored profile is bare).
const BOUND = { aws_connections: ["prod-read", "staging-read"], tokens: ["grafana-prod"] };
const boundPage = () => {
  const t = page();
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], BOUND);
  t.box.rowFor = (d) => Object.assign({}, PROFILES[1], { name: d.name });
  return t;
};

// Task 1 removed the Settings top bar, so a page head is where the page's "Esc ✕" is. The New profile and Duplicate pages draw the same head
// as the overview but with no action of their own (their Create is in the card's foot), and a head draws its divider only when there is an
// action before it (settingshead.js does the same): so these two end with Esc ✕ alone, and the overview keeps divider then Esc ✕.
test("the New profile and Duplicate heads have no action, so they end with Esc ✕ alone and no divider", async () => {
  const closes = (t) => t.calls.filter((c) => c.startsWith("close:"));
  const tail = (t) => {
    const acts = byCls(byCls(rootOf(t), "pfv-head")[0], "page-actions");
    assert.strictEqual(acts.length, 1, "the head's actions");
    return acts[0].children.filter((c) => c instanceof Node);
  };
  const n = await newPage();
  assert.strictEqual(n.run("pfvState").page, "new");
  const [esc, ...rest] = tail(n);
  assert.deepStrictEqual(rest, [], "Esc ✕ alone: a divider with nothing before it divides nothing");
  assert.strictEqual(byCls(rootOf(n), "set-sep").length, 0);
  assert.deepStrictEqual(classesOf(esc), ["btn", "btn-ghost", "btn-sm", "set-esc"], "settingsEscButton");
  assert.strictEqual(esc.getAttribute("aria-label"), "Close (Esc)");
  esc.click();
  assert.deepStrictEqual(closes(n), ["close:settings-modal"]);
  assert.strictEqual(byCls(rootOf(n), "btn-primary").length, 1, "Create is still the one primary");
  // The first-run page (no profile at all) is the New profile page too.
  const lone = page({ profiles: [] });
  await lone.box.pfvShow();
  assert.strictEqual(lone.run("pfvState").page, "new");
  assert.strictEqual(byCls(rootOf(lone), "set-esc").length, 1, "the first-run New profile page can be closed from the page");
  assert.strictEqual(byCls(rootOf(lone), "set-sep").length, 0);
  // Duplicate: the same tail.
  const d = page();
  await d.box.pfvShow("aws-ops");
  await dupFromMenu(d);
  assert.strictEqual(d.run("pfvState").page, "dup");
  const [desc, ...drest] = tail(d);
  assert.deepStrictEqual([classesOf(desc).includes("set-esc"), drest.length], [true, 0]);
  // The overview has actions before it, so it keeps the divider: Start session, ⋯, divider, Esc ✕.
  const o = page();
  await o.box.pfvShow("aws-ops");
  assert.strictEqual(byCls(rootOf(o), "set-esc").length, 1);
  assert.strictEqual(byCls(rootOf(o), "set-sep").length, 1);
  assert.deepStrictEqual([...o.box.pfvHeadTail(true)].map((n) => classesOf(n)[0]), ["set-sep", "btn"]);
  assert.deepStrictEqual([...o.box.pfvHeadTail(false)].map((n) => classesOf(n)[0]), ["btn"]);
});

test("New profile's and Duplicate's head is the kit page head, as every other head: h1.page-title over p.page-desc, no h2 and no head classes of its own (G3-D1 / P7)", async () => {
  const kinds = (root) => {
    const head = byCls(root, "pfv-head")[0];
    const h = head.all((n) => n.tag === "h1" || n.tag === "h2" || n.tag === "h3");
    return {
      heads: h.map((n) => n.tag + "." + classesOf(n).join(".")),
      desc: byCls(head, "page-desc").map((n) => n.tag),
      main: classesOf(byCls(head, "pfv-head-main")[0]),
      own: ["pfv-title-name", "pfv-hsub"].filter((c) => byCls(root, c).length),
    };
  };
  const t = await newPage();
  assert.deepStrictEqual(kinds(rootOf(t)), { heads: ["h1.page-title"], desc: [], main: ["page-head-text", "pfv-head-main"], own: [] }, "New project: a title alone, as the mockup draws it");
  const d = page();
  await d.box.pfvShow("aws-ops");
  await dupFromMenu(d);
  assert.strictEqual(d.run("pfvState").page, "dup");
  assert.deepStrictEqual(kinds(rootOf(d)), { heads: ["h1.page-title"], desc: ["p"], main: ["page-head-text", "pfv-head-main"], own: [] }, "Duplicate");
  // Esc ✕ stays alone at the end (no divider, no head action).
  for (const x of [t, d]) {
    assert.deepStrictEqual([byCls(rootOf(x), "set-esc").length, byCls(rootOf(x), "set-sep").length], [1, 0]);
  }
});

const FOLDER = "/home/you/code/culilab-assets";
const pickFolder = (t, p) => lastPicker(t).pick(p || FOLDER);
const nameRow = (t) => byCls(rootOf(t), "pfn-name")[0];
const nameLink = (t) => { const r = nameRow(t); return r ? byCls(r, "pfv-link")[0] : undefined; };
const openName = (t) => nameLink(t).click();
// The api calls a Create made before it sent the project: what it read first.
const beforePost = (t) => t.calls.slice(0, Math.max(0, t.calls.indexOf("POST /api/profiles"))).filter((c) => c.startsWith("GET"));
// New project, as a user does it: a folder, then Create.
const pressEnter = (n) => n.onkeydown({ key: "Enter", preventDefault() {} });
const createNew = async (t, folder) => { pickFolder(t, folder); await btn(t, "Create").click(); };

test("New project asks for one folder: Name: <slug> as a link under it, Create and Cancel, and nothing about Host or Box", async () => {
  const t = await newPage();
  const root = rootOf(t);
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.strictEqual(t.run("pfvState").name, "", "no profile is on screen");
  assert.deepStrictEqual(titles(root), ["New project"]);
  assert.strictEqual(byCls(root, "page-title")[0].getAttribute("title"), "New project");
  assert.deepStrictEqual(subs(root), [], "no page description: the page is one field");
  assert.deepStrictEqual(texts(root, "pfv-flabel"), ["Folder"]);
  assert.strictEqual(field(t, "folder").getAttribute("placeholder"), "~/work/payments-api");
  assert.strictEqual(root.all((n) => n.tag === "input").length, 1, "the folder is the only field until the name is opened");
  assert.strictEqual(nameRow(t), undefined, "no folder yet: no name to show");
  pickFolder(t);
  assert.strictEqual(nameRow(t).own, "Name: ");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
  assert.strictEqual(nameRow(t).textContent, "Name: culilab-assets");
  assert.strictEqual(nameLink(t).tag, "button", "a control: it can be reached by Tab");
  assert.strictEqual(root.all((n) => n.tag === "input").length, 1, "the name is text with a link until it is clicked");
  // The page says nothing of where it runs: no tier cards, no sentence, no word for it.
  const said = root.textContent;
  assert.doesNotMatch(said, /Host|Box|box|container|Where it runs|On this machine|Docker|profile/);
  assert.strictEqual(field(t, "tier-box"), undefined);
  assert.strictEqual(field(t, "tier-host"), undefined);
  assert.strictEqual(byCls(root, "pfv-card").length + byCls(root, "opt-card").length, 0);
  assert.strictEqual(byCls(root, "pfv-newafter").length, 0, "the 'starts as Claude Code' line is gone");
  // Create and Cancel, in the card's foot; Create is the one primary.
  const foot = byCls(root, "pfv-newfoot")[0];
  assert.deepStrictEqual(foot.children.filter((c) => c instanceof Node).map((c) => c.textContent), ["Create", "Cancel"]);
  assert.deepStrictEqual(classesOf(btn(t, "Create")), ["btn", "btn-primary"], "the kit's primary");
  assert.deepStrictEqual(classesOf(btn(t, "Cancel")), ["btn"], "Cancel is a secondary: never ghost, never primary");
  assert.strictEqual(byCls(root, "btn-primary").length, 1);
  // The nav: "+ New project" is the current row, no profile is.
  const nav = t.els["pf-navlist"].children;
  assert.deepStrictEqual(nav.filter((n) => n.getAttribute("aria-current") === "true").map((n) => n.textContent), ["+ New project"]);
  assert.strictEqual(byCls(root, "pfv-block").length, 0, "no read view");
});

test("New project: focus starts in Folder without opening its list", async () => {
  const t = await newPage();
  assert.strictEqual(Node.focused, field(t, "folder"));
  assert.strictEqual(lastPicker(t).opened, 0, "the dropdown is for the user to ask for");
});

test("the name follows the folder until the user edits it: slugged, cut to 24, -2 while taken, and a Template's name counts as taken", async () => {
  const t = await newPage();
  pickFolder(t, "/home/you/code/culilab-assets");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
  pickFolder(t, "/home/you/work/My Repo.git");
  assert.strictEqual(nameLink(t).textContent, "My-Repo.git", "the link follows the folder");
  pickFolder(t, "/home/you/claude");
  assert.strictEqual(nameLink(t).textContent, "claude-2", "claude is a Template's name");
  pickFolder(t, "/home/you/work/payments-api");
  assert.strictEqual(nameLink(t).textContent, "payments-api");
  pickFolder(t, "/home/you/日本");
  assert.strictEqual(nameLink(t).textContent, "project");
  pickFolder(t, "/home/you/" + "q".repeat(30));
  assert.strictEqual(nameLink(t).textContent, "q".repeat(24));
  // Aws-ops exists: a folder with its name gets the next free one.
  pickFolder(t, "/home/you/aws-ops");
  assert.strictEqual(nameLink(t).textContent, "aws-ops-2");
  // Emptying the folder takes the name away; a folder brings it back.
  lastPicker(t).type("");
  assert.strictEqual(nameRow(t), undefined);
  pickFolder(t, "/home/you/code/culilab-assets");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
});

test("clicking the name opens a text field with it; once edited the name stays when the folder changes; Enter closes it", async () => {
  const t = await newPage();
  pickFolder(t);
  openName(t);
  const input = field(t, "name");
  assert.strictEqual(input.value, "culilab-assets");
  assert.strictEqual(Node.focused, input, "the field has focus");
  assert.strictEqual(nameLink(t), undefined, "the link is the field now");
  typeName(t, "assets-box");
  let prevented = false;
  input.onkeydown({ key: "Enter", preventDefault() { prevented = true; } });
  assert.strictEqual(prevented, true);
  assert.deepStrictEqual(t.box.posts, [], "Enter closes the field: it does not create");
  assert.strictEqual(field(t, "name"), undefined);
  assert.strictEqual(nameLink(t).textContent, "assets-box");
  pickFolder(t, "/home/you/code/other");
  assert.strictEqual(nameLink(t).textContent, "assets-box", "what the user typed is theirs");
  // Clearing the field goes back to the folder's name.
  openName(t);
  typeName(t, "   ");
  pressEnter(field(t, "name"));
  assert.strictEqual(nameLink(t).textContent, "other");
  pickFolder(t, "/home/you/code/third");
  assert.strictEqual(nameLink(t).textContent, "third", "and it follows the folder again");
  openName(t);
  typeName(t, "  kept ");
  pressEnter(field(t, "name"));
  assert.strictEqual(nameLink(t).textContent, "kept", "trimmed");
});

// Measured in a browser (task 12 fix round 1): the field is three rows and the link one line, so a repaint at the blur that a mousedown on Create
// causes moves the card's foot up ~50px before mouseup, and the click misses the button: no project. So leaving the field changes nothing on the
// page, and Create reads the open field's value.
test("leaving the name field (blur, change) does not close it or move the foot; one click on Create makes the project with the typed name", async () => {
  const t = await newPage();
  pickFolder(t);
  openName(t);
  const input = field(t, "name");
  typeName(t, "assets-fix");
  const root = rootOf(t);
  const box = input.parent.parent; // the field box's holder: the node the page repaints
  const before = { kids: box.children.slice(), foot: byCls(root, "pfv-newfoot")[0], create: btn(t, "Create"), nodes: root.all(() => true).length };
  // What a browser does when the mousedown on Create takes focus away: blur, then change. Whatever the page listens with runs.
  for (const ev of ["blur", "focusout", "change"]) for (const f of input.handlers[ev] || []) f({ target: input });
  if (typeof input.onchange === "function") input.onchange({ target: input });
  if (typeof input.onblur === "function") input.onblur({ target: input });
  assert.strictEqual(field(t, "name"), input, "the same open field");
  assert.strictEqual(nameLink(t), undefined, "not collapsed to the one-line link");
  assert.deepStrictEqual(box.children, before.kids, "nothing under the folder was redrawn");
  assert.strictEqual(byCls(root, "pfv-newfoot")[0], before.foot);
  assert.strictEqual(btn(t, "Create"), before.create, "the button the mousedown landed on is the one the mouseup lands on");
  assert.strictEqual(root.all(() => true).length, before.nodes, "the page has the same number of nodes");
  await btn(t, "Create").click();
  assert.deepStrictEqual(t.box.posts.map((p) => p.name), ["assets-fix"], "the open field's value is the name, in one click");
  assert.strictEqual(t.run("pfvState").name, "assets-fix");
  // An open field left blank is the folder's name at Create.
  const u = await newPage();
  pickFolder(u);
  openName(u);
  typeName(u, "");
  for (const f of (field(u, "name").handlers.change || [])) f({});
  if (typeof field(u, "name").onchange === "function") field(u, "name").onchange();
  await btn(u, "Create").click();
  assert.deepStrictEqual(u.box.posts.map((p) => p.name), ["culilab-assets"]);
});

test("pfNewSource: claude when it is a Template, else the first agent Template", () => {
  const t = page();
  const home = "/home/you";
  const src = (list) => t.box.pfNewSource(list, home);
  assert.strictEqual(src(PROFILES), "claude", "the config agent named claude");
  const tpl = (name, over) => view(name, Object.assign({ default_cwd: "" }, over));
  assert.strictEqual(src([tpl("mine", { source: "runtime" }), tpl("claude")]), "claude", "claude wins whatever the order");
  assert.strictEqual(src([tpl("claude", { default_cwd: home })]), "claude", "a folder of $HOME is no folder of its own");
  // claude holds a folder: it is a Project, so the first agent Template is the source, in the Templates' order (config first, then the user's A-Z).
  const projectClaude = view("claude", { default_cwd: "/home/you/work/x" });
  assert.strictEqual(src([projectClaude, tpl("zed"), tpl("alpha")]), "alpha");
  assert.strictEqual(src([projectClaude, tpl("zed"), tpl("cfg", { source: "config", editable: false })]), "cfg", "a config.json agent comes first");
  assert.strictEqual(src([projectClaude, view("sh", { claude: false, source: "builtin", default_cwd: "" }), tpl("zed")]), "zed", "a shell is not an agent");
  // Desk is a Template but not a Claude agent; a profile with a folder is no Template.
  assert.strictEqual(src([view("desk", { desk: true, claude: false }), view("w", { default_cwd: "/home/you/w" })]), null);
  assert.strictEqual(src([]), null);
  assert.strictEqual(src(undefined), null);
  assert.strictEqual(src([view("sh", { claude: false, source: "builtin", default_cwd: "" })]), null, "no agent Template at all");
});

test("pfnNewDoc: a Duplicate of the Template with default_cwd = the folder and runtime box; the Template is untouched", () => {
  const t = page();
  const src = { name: "claude", bin: "claude", base: "inherit", runtime: "host", account: "work", options: { model: "claude-opus-5-5" }, default_cwd: "/home/you", rev: "r9", schema: "old", aws_connections: ["prod-read"] };
  const copy = JSON.stringify(src);
  const doc = t.box.pfnNewDoc(src, "culilab-assets", "/home/you/code/culilab-assets");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(doc)), { name: "culilab-assets", bin: "claude", base: "inherit", runtime: "box", account: "work", options: { model: "claude-opus-5-5" },
    default_cwd: "/home/you/code/culilab-assets", aws_connections: ["prod-read"] });
  assert.strictEqual(JSON.stringify(src), copy, "the source doc is not mutated");
  assert.ok(!("rev" in doc) && !("schema" in doc));
  assert.strictEqual(t.box.pfnNewDoc({ name: "c", bin: "claude" }, "n", "/home/you/f").runtime, "box", "a Template with no runtime of its own still gets box");
  assert.strictEqual(t.box.pfnNewDoc({ name: "c", bin: "claude", runtime: "box" }, "n", " /home/you/f ").default_cwd, "/home/you/f");
});

test("Create POSTs a Duplicate of the claude template with default_cwd and runtime box, then opens the page", async () => {
  const t = await newPage();
  const CLAUDE_DOC = { name: "claude", bin: "claude", runtime: "host", account: "work", options: { model: "claude-opus-5-5" }, rev: "r9" };
  t.box.docs.claude = CLAUDE_DOC;
  pickFolder(t);
  t.calls.length = 0;
  await btn(t, "Create").click();
  assert.deepStrictEqual(beforePost(t), ["GET /api/profiles/claude"], "the Template is read, then the project is made");
  assert.deepStrictEqual(t.box.posts, [{ name: "culilab-assets", bin: "claude", runtime: "box", account: "work", options: { model: "claude-opus-5-5" }, default_cwd: FOLDER, schema: "sch-1" }]);
  assert.strictEqual(t.box.posts[0].bin, CLAUDE_DOC.bin);
  assert.ok(!("rev" in t.box.posts[0]), "no revision: it is a new profile");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm")), [], "nothing about Host to confirm");
  const st = t.run("pfvState");
  assert.strictEqual(st.page, "");
  assert.strictEqual(st.name, "culilab-assets");
  assert.deepStrictEqual(titles(rootOf(t)), ["culilab-assets"]);
  assert.deepStrictEqual(texts(rootOf(t), "pfv-folder"), ["~/code/culilab-assets"]);
  assert.ok(byCls(t.els["pf-navlist"], "pfv-ni-name").map((n) => n.textContent).includes("culilab-assets"));
  assert.strictEqual(t.box.pickers[0].destroyed, true, "the folder picker of the page is gone");
  assert.strictEqual(t.run("pfvState").pending, false);
});

test("Create sends the name the user typed, and the first Template when there is no claude", async () => {
  const t = await newPage();
  pickFolder(t);
  openName(t);
  typeName(t, "  assets-box ");
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts[0].name, "assets-box");
  // No Template called claude: the first agent Template is copied.
  const agent = view("agent-x", { default_cwd: "", options: undefined });
  const u = page({ profiles: [agent, PROFILES[1]] });
  u.box.docs["agent-x"] = { name: "agent-x", bin: "claude", runtime: "box", options: { effort: "low" }, rev: "r4" };
  await u.box.pfvShow("aws-ops");
  await u.box.pfvNew();
  pickFolder(u);
  u.calls.length = 0;
  await btn(u, "Create").click();
  assert.ok(u.calls.includes("GET /api/profiles/agent-x"));
  assert.deepStrictEqual(u.box.posts, [{ name: "culilab-assets", bin: "claude", runtime: "box", options: { effort: "low" }, default_cwd: FOLDER, schema: "sch-1" }]);
});

test("with no Template to copy, Create makes a blank Claude Code project on box with the folder", async () => {
  const t = page({ profiles: [] });
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.strictEqual(t.box.pfNewSource([], "/home/you"), null);
  pickFolder(t);
  t.calls.length = 0;
  await btn(t, "Create").click();
  assert.deepStrictEqual(beforePost(t), [], "nothing to read");
  assert.deepStrictEqual(t.box.posts, [{ name: "culilab-assets", bin: "claude", base: "inherit", runtime: "box", default_cwd: FOLDER, schema: "sch-1" }]);
});

// Apps phase 1 (F3): the Library's "Create a project for this app" opens this page seeded from the app's needs, then goes back to the app's
// Turn on dialog with the new project's name.
test("New project for an app: the app's name and its one AWS connection; Create calls back with the project's name, once", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const done = [];
  const seed = { name: "cost-watch", aws_connections: ["prod-read"], note: "For the app cost-watch, with the AWS connection prod-read.", after: (n) => done.push(n) };
  assert.strictEqual(await t.box.pfvNew(seed), true);
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.deepStrictEqual(texts(rootOf(t), "page-desc"), ["For the app cost-watch, with the AWS connection prod-read."]);
  pickFolder(t);
  assert.strictEqual(nameLink(t).textContent, "cost-watch", "the app's name, not the folder's");
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].name, "cost-watch");
  assert.deepStrictEqual(t.box.posts[0].aws_connections, ["prod-read"]);
  assert.strictEqual(t.box.posts[0].default_cwd, FOLDER);
  assert.strictEqual(t.box.posts[0].runtime, "box");
  assert.deepStrictEqual(done, ["cost-watch"]);
  assert.strictEqual(t.run("pfvState").name, "cost-watch");
  // The seed is used once: the next New project is a plain one.
  await t.box.pfvNew();
  assert.deepStrictEqual(texts(rootOf(t), "page-desc"), []);
  pickFolder(t);
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
  await btn(t, "Create").click();
  assert.deepStrictEqual(done, ["cost-watch"]);
  assert.strictEqual(t.box.posts[1].aws_connections, undefined);
});

test("New project for an app while the New project page is already open: the page starts again with the seed", async () => {
  const t = await newPage();
  assert.strictEqual(await t.box.pfvNew({ name: "cost-watch", aws_connections: [], note: "For the app cost-watch.", after: () => {} }), true);
  assert.deepStrictEqual(texts(rootOf(t), "page-desc"), ["For the app cost-watch."]);
  pickFolder(t);
  assert.strictEqual(nameLink(t).textContent, "cost-watch");
});

test("a Template that cannot be read leaves the page as it was and says so at the top", async () => {
  const t = await newPage();
  t.box.getFail = apiErr(500, { error: "boom" });
  pickFolder(t);
  await btn(t, "Create").click();
  assert.deepStrictEqual(t.box.posts, []);
  assert.deepStrictEqual(texts(rootOf(t), "pfv-err"), ["Load failed: boom"]);
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets", "what was chosen stays");
  t.box.getFail = null;
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 1, "and Create works again");
  assert.deepStrictEqual(texts(rootOf(t), "pfv-err"), []);
});

test("Create twice in a row sends one", async () => {
  const t = await newPage();
  pickFolder(t);
  const a = btn(t, "Create").click();
  const b = btn(t, "Create").click();
  await Promise.all([a, b]);
  assert.strictEqual(t.box.posts.length, 1);
});

test("a name taken meanwhile (409 profile_exists): the list is read again and the next free name is offered, under Name with the reason", async () => {
  const t = await newPage();
  pickFolder(t);
  t.box.postFail = apiErr(409, { error: "a profile with this name already exists; nothing was saved", code: "profile_exists" });
  const real = t.box.loadProfiles;
  // Another tab made culilab-assets meanwhile: the refetched list has it.
  t.box.loadProfiles = async (q) => { t.box.profiles = t.box.profiles.concat([view("culilab-assets", { default_cwd: "/home/you/else" })]); return real(q); };
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.run("pfvState").page, "new", "still on the page");
  assert.strictEqual(field(t, "name").value, "culilab-assets-2", "the next free name is in the open name field");
  assert.deepStrictEqual(nameErr(t), ['A project named "culilab-assets" already exists. Pick another name.']);
  assert.strictEqual(Node.focused, field(t, "name"));
  assert.strictEqual(field(t, "folder").value, FOLDER, "the folder stays");
  t.box.postFail = null;
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 2);
  assert.strictEqual(t.box.posts[1].name, "culilab-assets-2");
  assert.strictEqual(t.run("pfvState").name, "culilab-assets-2", "and the page opens");
  // A name the user typed is not replaced: it is refused under Name and stays.
  const u = await newPage();
  pickFolder(u);
  openName(u);
  typeName(u, "fresh");
  u.box.postFail = apiErr(409, { error: "a profile with this name already exists; nothing was saved", code: "profile_exists" });
  u.calls.length = 0;
  await btn(u, "Create").click();
  assert.deepStrictEqual(nameErr(u), ['A project named "fresh" already exists. Pick another name.']);
  assert.strictEqual(field(u, "name").value, "fresh");
  assert.ok(u.calls.includes("loadProfiles"));
});

test("Create with no folder is refused under Folder before anything is sent, and picking one takes the refusal away", async () => {
  const t = await newPage();
  t.calls.length = 0;
  await btn(t, "Create").click();
  assert.deepStrictEqual(wsErr(t), ["Pick the folder this project works in."]);
  assert.deepStrictEqual(POSTS(t), []);
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("GET")), [], "the Template is not even read");
  assert.strictEqual(field(t, "folder").getAttribute("aria-invalid"), "true");
  assert.strictEqual(Node.focused, field(t, "folder"));
  pickFolder(t);
  assert.deepStrictEqual(wsErr(t).filter((x) => x !== ""), [], "(the emptied line is hidden)");
  assert.strictEqual(field(t, "folder").getAttribute("aria-invalid"), null);
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 1);
});

test("a half-typed folder is not a folder: Create refuses it under Folder", async () => {
  const t = await newPage();
  lastPicker(t).type("proj");
  await btn(t, "Create").click();
  assert.deepStrictEqual(wsErr(t), ["Use a full path that starts with /"]);
  assert.deepStrictEqual(POSTS(t), []);
  assert.strictEqual(field(t, "folder").value, "proj", "what was typed stays");
  lastPicker(t).type("/home/you/proj");
  assert.strictEqual(nameLink(t).textContent, "proj", "a path typed in full names the project too");
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts.length, 1);
});

test("an empty name field falls back to the folder's name instead of refusing", async () => {
  const t = await newPage();
  pickFolder(t);
  openName(t);
  typeName(t, "");
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts[0].name, "culilab-assets");
});

test("the name is worked out again at Create, from the list as it is then", async () => {
  const t = await newPage();
  pickFolder(t);
  t.box.profiles = t.box.profiles.concat([view("culilab-assets", { default_cwd: "/home/you/else" })]);
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts[0].name, "culilab-assets-2");
});

test("a typed name that is taken is refused under Name, with the field open", async () => {
  const t = await newPage();
  pickFolder(t);
  openName(t);
  typeName(t, "aws-ops");
  await btn(t, "Create").click();
  assert.deepStrictEqual(POSTS(t), [], "refused before anything is sent");
  assert.deepStrictEqual(nameErr(t), ['A project named "aws-ops" already exists. Pick another name.']);
  assert.deepStrictEqual(texts(rootOf(t), "pfv-err"), [], "under the field, not at the top of the page");
  assert.strictEqual(Node.focused, field(t, "name"));
  assert.strictEqual(field(t, "name").getAttribute("aria-invalid"), "true");
  typeName(t, "aws-ops-x");
  assert.deepStrictEqual(nameErr(t), [], "typing takes the refusal away");
  // The name is refused while its link is closed too: the field opens to show it.
  const u = await newPage();
  pickFolder(u);
  u.box.postFail = apiErr(400, { error: "profile requires a name and bin", field: "name" });
  await btn(u, "Create").click();
  assert.deepStrictEqual(nameErr(u), ["profile requires a name and bin"]);
});

test("a refusal that is not about the name is said at the top, or under Folder, and keeps what was chosen", async () => {
  const t = await newPage();
  pickFolder(t, "/home/you/work/x");
  t.box.postFail = apiErr(400, { error: 'profile "x": default_cwd must be an absolute path', field: "default_cwd" });
  await btn(t, "Create").click();
  assert.deepStrictEqual(wsErr(t), ["Use a full path that starts with /"], "the folder is the project's default_cwd: it lands under Folder");
  t.box.postFail = apiErr(400, { error: "something the page has no field for" });
  await btn(t, "Create").click();
  assert.deepStrictEqual(texts(rootOf(t), "pfv-err"), ["something the page has no field for"]);
  assert.strictEqual(nameLink(t).textContent, "x");
  assert.strictEqual(t.run("pfvState").page, "new");
});

test("Cancel on New project goes back to the profile it came from", async () => {
  const t = await newPage();
  pickFolder(t);
  await btn(t, "Cancel").click();
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm")), [], "Cancel is the user's own answer");
  assert.strictEqual(t.run("pfvState").page, "");
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.deepStrictEqual(titles(rootOf(t)), ["aws-ops"]);
  assert.strictEqual(t.box.pickers[0].destroyed, true);
  // With no profile to go back to there is no Cancel to press.
  const e = page({ profiles: [] });
  await e.box.pfvNew();
  assert.strictEqual(byText(rootOf(e), "button", "Cancel").length, 0);
  assert.strictEqual(byText(rootOf(e), "button", "Create").length, 1);
});

test("New project: the nav's + New project opens it, and again changes nothing", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  await navAdd(t).click();
  assert.strictEqual(t.run("pfvState").page, "new");
  pickFolder(t);
  const before = field(t, "folder");
  await navAdd(t).click();
  assert.strictEqual(field(t, "folder"), before, "the same page, not drawn again");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm")), []);
});

test("the box availability arriving after the page opened does not draw it again", async () => {
  const t = page({ metaLoaded: false });
  await t.box.pfvShow("aws-ops");
  await t.box.pfvNew();
  pickFolder(t);
  const before = field(t, "folder");
  Object.assign(t.box, { metaLoaded: true }, NO_DOCKER);
  t.box.pfvMetaChanged();
  assert.strictEqual(field(t, "folder"), before, "the page never asks about boxes, so it has nothing to redraw");
  assert.strictEqual(t.box.pickers.length, 1);
  assert.strictEqual(nameLink(t).textContent, "culilab-assets");
  await btn(t, "Create").click();
  assert.strictEqual(t.box.posts[0].runtime, "box", "box with or without Docker: the project page says what a box needs");
});

test("leaving a New project page that has a folder chosen asks first; an untouched one just goes", async () => {
  const t = await newPage({ confirmAnswer: false });
  pickFolder(t);
  nav(t, "infra-terraform").click();
  await settle();
  assert.ok(t.calls.includes("confirm:Discard unsaved changes?:danger"));
  assert.ok(!/""/.test(t.box.asked[0].body), "the question does not name a profile that has no name: " + t.box.asked[0].body);
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.strictEqual(nameLink(t).textContent, "culilab-assets", "Keep editing leaves the page as it was");
  assert.strictEqual(t.run("pfvState").pending, true);
  t.box.confirmAnswer = true;
  nav(t, "infra-terraform").click();
  await settle();
  assert.strictEqual(t.run("pfvState").page, "");
  assert.strictEqual(t.run("pfvState").name, "infra-terraform");
  assert.strictEqual(t.box.pickers[0].destroyed, true, "the folder picker goes with the page");
  // Nothing chosen: no question. The name the page worked out is not a change of the user's.
  const u = await newPage();
  nav(u, "infra-terraform").click();
  await settle();
  assert.deepStrictEqual(u.calls.filter((c) => c.startsWith("confirm")), []);
  assert.strictEqual(u.run("pfvState").name, "infra-terraform");
});

test("a typed name is a change the page asks about; the one it worked out is not", async () => {
  const t = await newPage({ confirmAnswer: false });
  pickFolder(t);
  lastPicker(t).type("");
  assert.strictEqual(nameRow(t), undefined);
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.draft)"), false, "a folder picked and emptied again is no change");
  pickFolder(t);
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.draft)"), true);
  openName(t);
  typeName(t, "mine");
  lastPicker(t).type("");
  assert.strictEqual(t.run("pfvEditDirty(pfvState.edits.draft)"), true, "the name is the user's own");
});

test("closing the page and Esc go through the same question as any way out of a New project page", async () => {
  const t = await newPage({ confirmAnswer: false });
  pickFolder(t);
  const go = t.box.pfvPageLeave("esc");
  assert.ok(go && typeof go.then === "function", "a question, not an answer");
  assert.strictEqual(await go, false);
  assert.ok(t.calls.includes("confirm:Discard unsaved changes?:danger"));
  t.box.confirmAnswer = true;
  assert.strictEqual(await t.box.pfvPageLeave("click"), true);
  assert.strictEqual(t.run("pfvState").page, "", "the page ended with the answer");
});

test("Esc closes an open folder dropdown before it leaves the page", async () => {
  const t = await newPage();
  const picker = lastPicker(t);
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  picker.open();
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  assert.strictEqual(t.box.pfvPageLeave("esc"), false, "the dropdown took the Esc");
  assert.strictEqual(picker.isOpen(), false);
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  assert.strictEqual(t.box.pfvPageLeave("esc"), true, "nothing chosen: the next Esc leaves");
});

test("the New project page waits for nothing on a phone's modal", async () => {
  const t = page();
  t.els["settings-modal"].classList.remove("as-page");
  assert.strictEqual(await t.box.pfvNew(), false);
  assert.strictEqual(await t.box.pfvDuplicate("aws-ops"), false);
  assert.strictEqual(t.els["pfv-in"].children.length, 0);
  assert.deepStrictEqual(t.calls, []);
});

test("deleting the last profile in the list leaves the page on New project, not a blank pane", async () => {
  const t = page({ profiles: [view("solo", { runtime: "host" })] });
  t.box.docs.solo = { name: "solo", bin: "claude", runtime: "host", rev: "r1" };
  await t.box.pfvShow("solo");
  t.box.gone = "solo";
  await t.box.pfvDelete();
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.deepStrictEqual(titles(rootOf(t)), ["New project"]);
  assert.strictEqual(byText(rootOf(t), "button", "Cancel").length, 0, "nothing to go back to");
});

test("a New project page that came up while an older pfvShow was still loading is not replaced by it", async () => {
  const t = page({ profilesLoaded: false });
  const first = t.box.pfvShow();
  await t.box.pfvNew();
  await first;
  assert.strictEqual(t.run("pfvState").page, "new", "the older show gave way");
  assert.deepStrictEqual(titles(rootOf(t)), ["New project"]);
});

test("the next steps open what they say: cloud access with the choice open, the agent, a folder", async () => {
  const t = await newPage();
  await createNew(t);
  nextBtn(t, "Add cloud access").click();
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.strictEqual(t.run("pfvState").picker, "access");
  assert.strictEqual(byCls(rootOf(t), "pfv-next").length, 1, "the steps stay while the user works through them");
  clickBtn(blockOf(t, "access"), "Cancel");
  nextBtn(t, "Pick a model").click();
  assert.strictEqual(t.run("pfvState").openBlock, "more");
  clickBtn(blockOf(t, "more"), "Cancel");
  nextBtn(t, "Add a folder it can read").click();
  assert.strictEqual(t.run("pfvState").openBlock, "access");
  assert.strictEqual(t.run("pfvState").picker, "access");
});

test("the next steps go with the first save and with the profile", async () => {
  const t = await newPage();
  await createNew(t);
  nextBtn(t, "Pick a model").click();
  t.box.OPTION_DEFS = OPTION_DEFS;
  pickModel(t, "claude-sonnet-5");
  await clickBtn(blockOf(t, "more"), "Save");
  assert.strictEqual(byCls(rootOf(t), "pfv-next").length, 0, "a saved change ends the first-steps list");
  const u = await newPage();
  await createNew(u, "/home/you/code/p2");
  assert.strictEqual(byCls(rootOf(u), "pfv-next").length, 1);
  await u.box.pfvShow("aws-ops");
  await u.box.pfvShow("p2");
  assert.strictEqual(byCls(rootOf(u), "pfv-next").length, 0, "leaving the profile ends it");
});

// --- Duplicate -----------------------------------------------------------------------------------------------------------------

const dupFromMenu = async (t, label) => {
  const more = byCls(rootOf(t), "btn-icon")[0];
  if (more) more.click();
  await dupMenu(t, label).click();
};
// The copy list's Cloud and tokens rows (pfv-new.js draws today's sections there: cloud, reachable, agent, network, advanced).
const cloudNames = (t) => texts(blockOf(t, "cloud"), "pfv-nm");

test("Duplicate opens the New profile page filled in, with what the copy will also get, and writes nothing", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const original = ["prod-read", "staging-read", "grafana-prod"];
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-aval").slice(0, 3).map((l) => l.replace(/^AWS /, "").split(/ |·/)[0]), original, "the read view lists them");
  await dupFromMenu(t);
  const root = rootOf(t);
  assert.strictEqual(t.run("pfvState").page, "dup");
  assert.deepStrictEqual(titles(root), ["Copy of aws-ops"]);
  assert.deepStrictEqual(subs(root), ["A new project with the same settings as aws-ops. Give it a name and check the rest."]);
  assert.strictEqual(field(t, "name").value, "", "names cannot change later, so the user picks it");
  assert.strictEqual(field(t, "name").getAttribute("placeholder"), "aws-ops-copy");
  assert.strictEqual(field(t, "tier-box").checked, true, "where it runs is copied");
  assert.strictEqual(lastPicker(t).v, "/home/you/work/payments-api", "and the workspace");
  assert.ok(texts(root, "pfv-hint").includes("Copied from aws-ops. In a box, the only place it can write."));
  // The list: the read view's words, then the buttons.
  assert.deepStrictEqual(texts(root, "pfv-sheet-h"), ["This copy will also get"]);
  assert.deepStrictEqual(texts(root, "pfv-label"), ["Cloud and tokens", "Folders and websites", "Agent", "Websites", "Advanced"]);
  // F12 (spec §6 words table): the sheet says Websites, never Also reachable, Domain, Network or allowlist.
  assert.doesNotMatch(root.textContent, /Also reachable|Domain|Network|allowlist|internet hosts/);
  assert.deepStrictEqual(cloudNames(t), ["prod-readPROD", "staging-read", "grafana-prodproduction"], "the rows the read view lists");
  assert.deepStrictEqual(texts(blockOf(t, "cloud"), "pfv-tnote"), ["Long-lived; the agent can read it while it runs"]);
  assert.deepStrictEqual(texts(blockOf(t, "agent"), "pfv-main"), ["Claude Code with claude-opus-5-5, high effort"]);
  assert.deepStrictEqual(texts(blockOf(t, "advanced"), "pfv-main"), ["None set"]);
  assert.strictEqual(byText(root, "button", "Remove").length, 0, "a list, not a form: nothing to remove here");
  assert.deepStrictEqual(classesOf(btn(t, "Create copy")), ["btn", "btn-primary"], "the kit's primary");
  assert.strictEqual(byText(root, "button", "Create profile").length, 0);
  assert.deepStrictEqual(texts(root, "pfv-dup-note"), ["Nothing is saved until you click Create copy."]);
  assert.deepStrictEqual(t.calls.filter((c) => /^(POST|PUT)/.test(c)), []);
  // aws-ops is no longer the current nav row: "+ New project" is.
  assert.deepStrictEqual(t.els["pf-navlist"].children.filter((n) => n.getAttribute("aria-current") === "true").map((n) => n.textContent), ["+ New project"]);
});

test("Create copy writes every binding under the typed name and the copy's overview lists the same rows", async () => {
  const t = boundPage();
  await t.box.pfvShow("aws-ops");
  const original = texts(blockOf(t, "access"), "pfv-aval");
  await dupFromMenu(t);
  await btn(t, "Create copy").click();
  assert.deepStrictEqual(nameErr(t), ["Give the project a name."]);
  assert.deepStrictEqual(POSTS(t), []);
  typeName(t, "aws-ops-copy");
  await btn(t, "Create copy").click();
  const want = Object.assign({}, DOCS["aws-ops"], BOUND, { name: "aws-ops-copy", schema: "sch-1" });
  delete want.rev;
  assert.deepStrictEqual(t.box.posts, [want], "every binding, the agent and the folder; no revision");
  assert.strictEqual(t.run("pfvState").name, "aws-ops-copy");
  assert.deepStrictEqual(titles(rootOf(t)), ["aws-ops-copy"]);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "pfv-aval"), original, "the copy lists the same Access rows");
  // The status line, and no next steps: a copy already has what it needs (R59; the steps are New profile's, b-created).
  assert.deepStrictEqual(texts(rootOf(t), "pfv-next-p"), ["Project created. It can start sessions now."]);
  assert.strictEqual(byCls(rootOf(t), "pfv-next-btn").length, 0);
  assert.deepStrictEqual(texts(rootOf(t), "pfv-next-h"), []);
});

test("a taken name is refused under Name on a copy as well", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  typeName(t, "infra-terraform");
  await btn(t, "Create copy").click();
  assert.deepStrictEqual(nameErr(t), ['A project named "infra-terraform" already exists. Pick another name.']);
  assert.deepStrictEqual(POSTS(t), []);
});

test("a copy that runs on this machine lists its credentials, asks with their names, posts nothing on Cancel and keeps them", async () => {
  const t = boundPage();
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  const inBox = cloudNames(t);
  pickTier(t, "host");
  assert.deepStrictEqual(texts(rootOf(t), "pfv-label"), ["Cloud and tokens", "Agent", "Advanced"], "the list is what the copy will have: no folders, no websites");
  assert.deepStrictEqual(cloudNames(t), inBox, "the same credentials as in a box");
  assert.match(rootOf(t).textContent, /For grafana\.acme\.example\.com/);
  assert.doesNotMatch(rootOf(t).textContent, /Reaches/, "nothing on Host holds a token to its hosts");
  typeName(t, "aws-host");
  const asked = recordAsks(t, false);
  await btn(t, "Create copy").click();
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(asked[0].title, "Save as host");
  assert.strictEqual(asked[0].body, 'Sessions from "aws-host" will run with no container, as your user, with everything you can reach: your whole home directory, your SSH keys, your Docker socket. ' +
    "Its credentials (token grafana-prod; AWS prod-read, staging-read) come along as the default, not a limit: any program running as you can get them. Save it that way?");
  assert.strictEqual(asked[0].extra, undefined, "nothing is removed from this copy");
  assert.deepStrictEqual(t.calls.filter((c) => /^(POST|PUT)/.test(c)), [], "Cancel posts nothing");
  assert.strictEqual(t.box.posts.length, 0);
  assert.strictEqual(t.run("pfvState").page, "dup", "and the page stays with what was typed");
  recordAsks(t, true);
  await btn(t, "Create copy").click();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].runtime, "host");
  assert.deepStrictEqual([t.box.posts[0].aws_connections, t.box.posts[0].tokens], [BOUND.aws_connections, BOUND.tokens], "the credentials come along");
  assert.strictEqual(t.box.posts[0].default_cwd, "/home/you/work/payments-api");
  assert.strictEqual(t.box.posts[0].options.model, "claude-opus-5-5", "the agent comes along");
});

test("duplicate of a config.json profile creates an editable profile", async () => {
  const t = page();
  await t.box.pfvShow("claude");
  assert.deepStrictEqual(texts(rootOf(t), "pfv-note"), ["Defined in config.json. Duplicate it to change it."]);
  await dupMenu(t).click();
  assert.strictEqual(t.run("pfvState").page, "dup");
  assert.deepStrictEqual(titles(rootOf(t)), ["Copy of claude"]);
  assert.strictEqual(field(t, "name").getAttribute("placeholder"), "claude-copy");
  assert.strictEqual(field(t, "tier-host").checked, true, "claude runs on this machine");
  typeName(t, "claude-copy");
  await btn(t, "Create copy").click();
  assert.ok(t.calls.includes("confirm:Save as host:danger"), "a host copy asks the same question");
  assert.deepStrictEqual(t.box.posts, [{ name: "claude-copy", bin: "claude", runtime: "host", schema: "sch-1" }], "nothing of config.json's source rides along");
  assert.strictEqual(t.run("pfvState").name, "claude-copy");
  const root = rootOf(t);
  assert.deepStrictEqual(texts(root, "pfv-note"), [], "no config.json line");
  assert.ok(byText(root, "button", "Edit").length > 0, "a profile you can edit");
  assert.strictEqual(byText(root, "button", "Duplicate…").length, 1, "the menu's Duplicate…");
});

test("duplicating a private copy gives the copy its own folder, and it stays in a box", async () => {
  const t = clonePage();
  await t.box.pfvShow("gitops-clone");
  await dupFromMenu(t);
  assert.strictEqual(lastPicker(t).v, "/home/you/work/k8s-gitops", "the workspace of a private copy is the folder it copies");
  assert.strictEqual(byText(rootOf(t), "button", "On this machine").length, 0);
  assert.strictEqual(field(t, "tier-host"), undefined, "a private copy needs a box: the host card is not drawn");
  assert.ok(texts(rootOf(t), "pfv-hint").includes("A private copy needs a box."));
  typeName(t, "gitops-2");
  await btn(t, "Create copy").click();
  assert.strictEqual(t.box.posts.length, 1);
  const post = t.box.posts[0];
  assert.strictEqual(post.clone_of, "/home/you/work/k8s-gitops");
  assert.strictEqual(post.default_cwd, "/home/you/box-clones/k8s-gitops-2", "never the source's own copy folder");
  assert.deepStrictEqual(post.clone_share, ["CLAUDE.md", "docs/a.md"]);
  assert.strictEqual(post.clone_no_auto_return, true);
  assert.ok(!("rev" in post));
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm")), []);
});

test("Cancel on a copy goes back to the profile it was made from", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  await btn(t, "Cancel").click();
  assert.strictEqual(t.run("pfvState").page, "");
  assert.strictEqual(t.run("pfvState").name, "aws-ops");
  assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm") || /^(POST|PUT)/.test(c)), []);
});

test("Duplicate asks first when a block has unsaved changes, and Keep editing stays on the profile", async () => {
  const t = page({ confirmAnswer: false });
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await dupFromMenu(t);
  assert.ok(t.calls.includes("confirm:Discard unsaved changes?:danger"));
  assert.strictEqual(t.run("pfvState").page, "");
  assert.strictEqual(t.run("pfvState").openBlock, "more");
  t.box.confirmAnswer = true;
  await dupFromMenu(t);
  assert.strictEqual(t.run("pfvState").page, "dup");
});

test("a copy made while the profile page holds a New profile page starts from the profile on screen only", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(await t.box.pfvDuplicate(), true);
  assert.strictEqual(await t.box.pfvDuplicate(), false, "there is no profile on screen to copy from the copy page");
  assert.strictEqual(t.run("pfvState").page, "dup");
});

test("a copy keeps its Where it runs cards, and choosing On this machine no longer says it cannot hold AWS, GitHub or tokens (Host may hold them)", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  assert.strictEqual(field(t, "tier-box").checked, true);
  pickTier(t, "host");
  assert.strictEqual(field(t, "tier-host").checked, true);
  assert.doesNotMatch(rootOf(t).textContent, /cannot hold/);
  pickTier(t, "box");
  assert.strictEqual(field(t, "tier-box").checked, true);
  const src = fs.readFileSync(path.join(STATIC, "pfv-new.js"), "utf8");
  for (const gone of ["PFN_HOST_HOLDS", "PFN_NEW_SUB", "PFN_NEW_AFTER", "cannot hold"]) assert.ok(!src.includes(gone), gone + " is gone from pfv-new.js");
});

test("New project never sends a tier the user did not choose: runtime box, with Docker or without", async () => {
  for (const over of [{}, NO_DOCKER]) {
    const t = await newPage(over);
    await createNew(t);
    assert.strictEqual(t.box.posts[0].runtime, "box");
    assert.deepStrictEqual(t.calls.filter((c) => c.startsWith("confirm")), []);
  }
});

test("every top-level name in pfv-new.js is pfn/PFN_ prefixed or a seam, and unique across the page scripts", () => {
  const names = (src) => new Set([...src.matchAll(/^(?:async\s+)?(?:function\s+|const\s+|let\s+|var\s+)([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]));
  const mine = names(fs.readFileSync(path.join(STATIC, "pfv-new.js"), "utf8"));
  assert.ok(mine.size > 10);
  const seams = new Set(["pfvNew", "pfvDuplicate", "pfvNextSteps", "pfNewSource"]);
  assert.ok([...mine].every((n) => /^(pfn|PFN_)/.test(n) || seams.has(n)), "every name is pfn/PFN_ prefixed or a seam: " + [...mine].join(", "));
  for (const n of seams) assert.ok(mine.has(n), n + " is declared here");
  const clashes = [];
  for (const f of fs.readdirSync(STATIC).filter((x) => x.endsWith(".js") && x !== "pfv-new.js")) {
    for (const n of names(fs.readFileSync(path.join(STATIC, f), "utf8"))) if (mine.has(n)) clashes.push(n + " (" + f + ")");
  }
  assert.deepStrictEqual(clashes, []);
});

test("the New profile editor registers through the seam, and index.html loads it after the page script and before app.js", () => {
  const t = page();
  assert.ok(t.run("PFV_EDITORS").draft, "the draft registered itself");
  assert.throws(() => t.box.pfvRegisterEditor("draft", {}), /registered twice: draft/);
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const tags = [...html.matchAll(/<script src="\/([a-z-]+\.js)"><\/script>/g)].map((m) => m[1]);
  assert.strictEqual(tags.filter((x) => x === "pfv-new.js").length, 1);
  assert.ok(tags.indexOf("pfv-new.js") > tags.indexOf("pfv-workspace.js"), "after the scripts whose helpers it calls");
  assert.ok(tags.indexOf("pfv-new.js") > tags.indexOf("wspicker.js") && tags.indexOf("pfv-new.js") < tags.indexOf("app.js"));
});

test("app.js gives the old New profile button the page's own New profile page on the desktop page, and keeps the phone's form after it", () => {
  const at = APP.indexOf('$("pf-new").addEventListener("click"');
  assert.ok(at >= 0);
  const click = APP.slice(at, APP.indexOf("\n});", at));
  assert.ok(click.indexOf("profilePageHolds(") >= 0 && click.indexOf("profilePageHolds(") < click.indexOf("pfvNew()"), "the hold (unsaved changes) first");
  assert.match(click, /pfvOnPage\(\)[^\n]*pfvNew\(\); return;/, "the desktop page opens its New profile page and stops");
  assert.ok(click.indexOf("pfvNew()") < click.indexOf("newProfile()"), "the phone's blank form is only reached when it is not the page");
  // The old Duplicate button is in the footer the page does not draw, and the page's own Duplicate (pfvDuplicate) does not go through it.
  assert.doesNotMatch(appFn("duplicateProfile"), /pfv/);
});

// --- fix round 1 ---------------------------------------------------------------------------------------------------------

// Every refusal Create can get lands where the user can see it: under the control it names, else at the top of the page.
test("every refusal of Create or Create copy is visible: under its field, else at the top", async () => {
  const draw = (t) => ({ top: texts(rootOf(t), "pfv-err"), name: field(t, "name") ? nameErr(t) : [], ws: field(t, "folder") ? wsErr(t) : [] });
  const cases = [
    // [how the server answers, where it must land, the words]
    [apiErr(400, { error: 'profile "x": default_cwd must be an absolute path', field: "default_cwd" }), "ws", "Use a full path that starts with /"],
    [apiErr(400, { error: "profile requires a name and bin", field: "name" }), "name", "profile requires a name and bin"],
    [apiErr(400, { error: 'profile "x": aws_connections[0] "gone" is not defined in aws_connections', field: "aws_connections[0]" }), "top", "Not found in Credentials. Remove it or create it."],
    [apiErr(400, { error: "something with no field" }), "top", "something with no field"],
    [apiErr(409, { error: "CuliBox was updated since this page was loaded; reload the page, then save again; nothing was saved", code: "page_outdated" }), "top", "CuliBox was updated since this page was loaded; reload the page, then save again; nothing was saved"],
    [new Error("boom"), "top", "Could not save this project."],
  ];
  for (const [fail, where, words] of cases) {
    const t = await newPage();
    pickFolder(t, "/home/you/code/refused");
    t.box.postFail = fail;
    await btn(t, "Create").click();
    const at = draw(t);
    const seen = where === "top" ? at.top : where === "name" ? at.name : at.ws;
    assert.deepStrictEqual(seen, [words], words);
    assert.strictEqual(t.run("pfvState").page, "new", "the page and what was chosen stay");
    assert.strictEqual(field(t, "folder").value, "/home/you/code/refused");
    assert.strictEqual(field(t, "name") ? field(t, "name").value : nameLink(t).textContent, "refused");
  }
});

test("a refusal of the copy's own folder on Create copy of a private copy is said at the top, not swallowed", async () => {
  // The Workspace control of a private copy is the folder to copy (clone_of); the copy's folder (default_cwd) has no control here.
  for (const [fail, where, words] of [
    [apiErr(400, { error: 'profile "gitops-2": clone_of requires default_cwd', field: "default_cwd" }), "top", 'clone_of requires default_cwd'],
    [apiErr(400, { error: 'profile "gitops-2": default_cwd must be an absolute path', field: "default_cwd" }), "top", "Use a full path that starts with /"],
    [apiErr(400, { error: 'profile "gitops-2": clone_of must be an absolute path', field: "clone_of" }), "ws", "Use a full path that starts with /"],
  ]) {
    const t = clonePage();
    await t.box.pfvShow("gitops-clone");
    await dupFromMenu(t);
    typeName(t, "gitops-2");
    t.box.postFail = fail;
    await btn(t, "Create copy").click();
    assert.strictEqual(t.box.posts.length, 1, "it was sent: the refusal is the server's");
    assert.deepStrictEqual(where === "top" ? texts(rootOf(t), "pfv-err") : wsErr(t), [words]);
    assert.strictEqual(t.run("pfvState").page, "dup");
  }
});

test("Create copy of a private copy with its folder emptied is refused under Workspace, before anything is sent", async () => {
  const t = clonePage();
  await t.box.pfvShow("gitops-clone");
  await dupFromMenu(t);
  typeName(t, "gitops-2");
  lastPicker(t).type("");
  await btn(t, "Create copy").click();
  assert.deepStrictEqual(wsErr(t), ["Private copy: pick the folder to copy."]);
  assert.deepStrictEqual(POSTS(t), []);
});

test("the folder picker and the tier cards are built in one place each, for Workspace, Runs in, New profile and Duplicate", () => {
  const files = fs.readdirSync(STATIC).filter((f) => /^(profilepage|pfv-[a-z]+)\.js$/.test(f));
  // The code, not the comments that name it.
  const code = (f) => fs.readFileSync(path.join(STATIC, f), "utf8").split("\n").filter((l) => !/^\s*\/\//.test(l)).join("\n");
  const count = (re) => files.map((f) => [f, (code(f).match(re) || []).length]).filter(([, n]) => n > 0);
  assert.deepStrictEqual(count(/createWsPicker\(/g), [["pfv-workspace.js", 1]], "one picker construction (its Esc and release wiring included)");
  assert.deepStrictEqual(count(/A container\. It writes only to its workspace/g), [["profilepage.js", 1]]);
  assert.deepStrictEqual(count(/Runs as you, with your files, your network and your credentials/g), [["profilepage.js", 1]]);
  assert.deepStrictEqual(count(/Docker found/g), [["profilepage.js", 1]]);
});

test("opening the page with no profile to show is the New profile page, not a blank pane", async () => {
  const t = page({ profiles: [] });
  await t.box.pfvShow();
  assert.strictEqual(t.run("pfvState").page, "new");
  assert.deepStrictEqual(titles(rootOf(t)), ["New project"]);
  assert.strictEqual(byText(rootOf(t), "button", "Cancel").length, 0, "nothing to go back to");
  // The Projects tab selected again leaves it as it is.
  pickFolder(t, "/home/you/code/half");
  await t.box.pfvShow();
  assert.strictEqual(nameLink(t).textContent, "half");
  // Not while a profile can be shown.
  const u = page();
  await u.box.pfvShow();
  assert.strictEqual(u.run("pfvState").page, "");
  assert.strictEqual(u.run("pfvState").name, "aws-ops", "the first one you own");
});

test("no Docker: a copy of a box profile keeps Box selectable with the reason under it, and host stays a choice", async () => {
  const t = page(NO_DOCKER);
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  const box = field(t, "tier-box");
  assert.strictEqual(box.checked, true, "the copy's tier is the source's");
  assert.strictEqual(box.disabled, false, "a copy of a box profile may stay one");
  assert.ok(texts(rootOf(t), "pfv-card-d").includes("Boxes are unavailable on this machine: Docker is not installed."));
  assert.ok(!texts(rootOf(t), "pfv-card-d").includes("Docker found"));
  assert.strictEqual(field(t, "tier-host").disabled, false);
  // It can be created as the box profile it copies, and the page does not promise sessions.
  typeName(t, "aws-box-copy");
  await btn(t, "Create copy").click();
  assert.strictEqual(t.box.posts[0].runtime, "box");
  assert.deepStrictEqual(texts(rootOf(t), "pfv-next-p"), ["Project created."]);
  // And the user can choose On this machine, then Box again.
  const u = page(NO_DOCKER);
  await u.box.pfvShow("aws-ops");
  await dupFromMenu(u);
  pickTier(u, "host");
  assert.strictEqual(field(u, "tier-host").checked, true);
  assert.strictEqual(field(u, "tier-box").disabled, false);
  pickTier(u, "box");
  assert.strictEqual(field(u, "tier-box").checked, true);
  // A host profile's copy on this machine has no Box to choose: as for New profile.
  const h = page(NO_DOCKER);
  await h.box.pfvShow("runbook-host");
  await dupFromMenu(h);
  assert.strictEqual(field(h, "tier-host").checked, true);
  assert.strictEqual(field(h, "tier-box").disabled, true);
});

test("after Duplicate -> + New project, Cancel goes back to the profile the copy was made from", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  await dupFromMenu(t);
  await navAdd(t).click();
  assert.strictEqual(t.run("pfvState").page, "new");
  await btn(t, "Cancel").click();
  assert.strictEqual(t.run("pfvState").name, "infra-terraform", "not the first profile you own");
});

// --- Task 15: the Credentials drawer over the profile page (spec 5.7) ----------------------------------------------------

// The page with the drawer's own parts (index.html's #cred-scrim and #cred-drawer, with its body, foot and status line) and the
// page's other parts beside them, and stand-ins for the Credentials flows that record how they were started. The stand-ins end
// the way credentials.js's do: credFlowCancel reports what the visit saved (st.saved, of kind st.kind) through onCreated, then onClose.
const FOCUSABLE_TAGS = ["button", "input", "select", "textarea"];
function drawerPage(over, doc) {
  const t = pickPage(over, doc);
  const scrim = new Node("div");
  const drawer = new Node("aside");
  const head = new Node("div"), body = new Node("div"), foot = new Node("div"), status = new Node("p");
  scrim.hidden = drawer.hidden = status.hidden = true;
  drawer.setAttribute("tabindex", "-1");
  drawer.append(head, body, status, foot);
  const behind = [new Node("div"), new Node("nav"), new Node("div")];
  t.els["settings-modal"].append(...behind, scrim, drawer);
  Object.assign(t.els, { "cred-scrim": scrim, "cred-drawer": drawer, "cred-drawer-head": head, "cred-drawer-body": body, "cred-drawer-foot": foot, "cred-drawer-status": status });
  // What the browser's querySelectorAll finds for the focus selector: the enabled controls and the links made tabbable.
  drawer.selectors = [];
  drawer.querySelectorAll = (sel) => {
    drawer.selectors.push(sel);
    return drawer.all((n) => (FOCUSABLE_TAGS.includes(n.tag) || (n.attrs.tabindex !== undefined && n.attrs.tabindex !== "-1")) && !n.disabled);
  };
  const st = { started: [], busy: false, drops: 0, cancels: 0, saved: [], kind: "aws", cur: null };
  const control = (tag, text) => { const n = new Node(tag); if (text) n.own = text; return n; };
  const draw = (kind, opts) => {
    st.started.push({ kind, opts });
    st.cur = opts;
    const crumb = control("a", "Credentials");
    crumb.className = "crumb";
    crumb.setAttribute("tabindex", "0");
    opts.head.replaceChildren(crumb);
    opts.host.replaceChildren(control("input"), control("button", "Tile"));
    opts.foot.replaceChildren(control("button", "Cancel"), control("button", opts.saveLabel || "Save"));
  };
  t.box.awsOpenAdd = (opts) => draw("aws", opts);
  t.box.credGitHubChoose = (opts) => draw("github", opts);
  t.box.credTokenAdd = (group, start, opts) => { st.group = group; st.start = start; draw("token", opts); };
  t.box.credFlowBusy = () => st.busy;
  t.box.credFlowDrop = () => { st.drops++; st.cur = null; };
  t.box.credFlowCancel = (opts) => {
    if (st.busy || !st.cur || st.cur !== opts) return false;
    st.cur = null;
    st.cancels++;
    if (st.saved.length) opts.onCreated(st.saved.slice(), st.kind);
    opts.onClose();
    return true;
  };
  return { t, st, drawer, scrim, head, body, foot, status, behind };
}
// The picker's "New ..." item of Cloud and tokens, from the read view.
const openDrawerFrom = async (d, title) => {
  await openPicker(d.t);
  optBtn(d.t, "access", title).click();
  return d.st.started[d.st.started.length - 1];
};
const SANDBOX = { name: "sandbox", account_id: "333333333333", region: "us-east-1" };
// The server defines these once the flow has saved them: what refreshCredLists reads.
const defineAfterRefresh = (t, over) => {
  t.box.refreshCredLists = async () => {
    t.calls.push("refreshCredLists");
    if (over.aws) t.box.awscEntries = t.box.awscEntries.concat(over.aws);
    if (over.tokens) t.box.stEntries = t.box.stEntries.concat(over.tokens);
    if (over.apps) t.box.ghApps = t.box.ghApps.concat(over.apps);
  };
};
const ownerRows = (t) => byCls(blockOf(t, "access"), "pfv-row").filter((r) => texts(r, "pfv-k")[0] === "GitHub");

test("a created AWS connection becomes a pending row", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  defineAfterRefresh(t, { aws: [{ name: "lab", account_id: "555555555555", region: "eu-west-1" }] });
  const flow = await openDrawerFrom(d, "New AWS connection…");
  assert.strictEqual(flow.kind, "aws");
  st.saved = ["lab"];
  assert.strictEqual(rowFor(t, "access", "AWS", "lab"), undefined, "nothing yet");
  assert.strictEqual(t.box.pfvCloseDrawer(), true);
  await settle();
  const row = rowFor(t, "access", "AWS", "lab");
  assert.ok(row, "the connection is a row of the open block");
  assert.deepStrictEqual(texts(row, "pfv-rsub"), ["account 555555555555, eu-west-1"], "defined by now: the read view's words, not Not found in Credentials");
  assert.strictEqual(byCls(row, "pfv-miss").length, 0);
  assert.strictEqual(unsavedNote(t).hidden, false, "it is pending");
  assert.deepStrictEqual(t.calls.filter((c) => /^(PUT|POST)/.test(c)), [], "nothing is sent until the block's Save");
  assert.ok(t.calls.indexOf("refreshCredLists") >= 0, "the lists were read before the row was drawn");
  await saveBlock(t, "access");
  assert.ok(t.box.puts[0].aws_connections.includes("lab"));
});

test("several AWS connections from one visit become several rows, each removable before Save", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  defineAfterRefresh(t, { aws: [{ name: "lab-a", account_id: "555555555555", region: "eu-west-1" }, { name: "lab-b", account_id: "666666666666", region: "eu-west-1" }] });
  await openDrawerFrom(d, "New AWS connection…");
  st.saved = ["lab-a", "lab-b"];
  t.box.pfvCloseDrawer();
  await settle();
  assert.ok(rowFor(t, "access", "AWS", "lab-a"));
  assert.ok(rowFor(t, "access", "AWS", "lab-b"));
  assert.strictEqual(Node.focused, field(t, "rm:aws:lab-b"), "focus is on the last row added");
  byText(rowFor(t, "access", "AWS", "lab-a"), "button", "Remove")[0].click();
  assert.strictEqual(rowFor(t, "access", "AWS", "lab-a"), undefined, "a row that was only just added is deleted outright");
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["lab-b", "prod-read", "staging-read"]);
});

test("closing the drawer without creating changes nothing", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  await openDrawerFrom(d, "New AWS connection…");
  const rows = rowsOf(t, "access").length;
  t.calls.length = 0;
  assert.strictEqual(t.box.pfvCloseDrawer(), true);
  await settle();
  assert.strictEqual(st.cancels, 1, "the flow was ended through its own Cancel path");
  assert.strictEqual(rowsOf(t, "access").length, rows);
  assert.strictEqual(unsavedNote(t).hidden, true);
  assert.ok(blockOf(t, "access").className.includes("pfv-editing"), "the block is still open");
  assert.deepStrictEqual(t.calls, [], "no refresh, no request");
  assert.strictEqual(t.run("pfvState").pending, false);
});

test("the drawer opens from a create item of the picker with a host, a foot, a label and a way to report, and takes over the page", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st, drawer, scrim, body, foot, behind } = d;
  const flow = await openDrawerFrom(d, "New AWS connection…");
  assert.strictEqual(flow.opts.host, body);
  assert.strictEqual(flow.opts.foot, foot);
  assert.strictEqual(flow.opts.head, d.head, "the header band, which stays put while the body scrolls");
  assert.strictEqual(typeof flow.opts.onIdle, "function");
  assert.strictEqual(flow.opts.saveLabel, "Save all and add", "the mockup's label for AWS");
  assert.strictEqual(typeof flow.opts.onCreated, "function");
  assert.strictEqual(typeof flow.opts.onClose, "function");
  assert.strictEqual(drawer.hidden, false);
  assert.strictEqual(scrim.hidden, false);
  assert.strictEqual(t.run("pfvState").drawer, true);
  assert.strictEqual(t.box.pfvEscTarget(), "drawer");
  assert.strictEqual(t.run("pfvState").picker, "", "the picker went when the drawer came");
  assert.deepStrictEqual(behind.map((n) => n.attrs.inert), ["", "", ""], "the page behind it is inert");
  assert.strictEqual(drawer.attrs.inert, undefined, "the drawer and its scrim are not");
  assert.strictEqual(scrim.attrs.inert, undefined);
  assert.strictEqual(st.started.length, 1);
  // Only one at a time.
  assert.strictEqual(t.box.pfvOpenDrawer("token"), false);
  assert.strictEqual(st.started.length, 1);
});

test("each kind starts its own Credentials flow in the drawer; the primary button reads 'and add'", async () => {
  const labels = {};
  for (const [title, kind] of [["New AWS connection…", "aws"], ["New GitHub App…", "github"], ["New service token…", "token"]]) {
    const d = drawerPage({ awscEntries: PICK_AWS });
    const flow = await openDrawerFrom(d, title);
    assert.strictEqual(flow.kind, kind, title);
    labels[kind] = flow.opts.saveLabel;
    if (kind === "token") assert.deepStrictEqual([d.st.group, d.st.start], [null, undefined], "today's default start, not a provider chosen for the user");
    assert.deepStrictEqual(d.foot.all((n) => n.tag === "button").map((n) => n.textContent), ["Cancel", labels[kind]]);
  }
  assert.deepStrictEqual(labels, { aws: "Save all and add", github: "Save and add", token: "Save and add" });
});

test("the drawer opens only while a block is open in edit mode", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  await d.t.box.pfvShow("aws-ops");
  assert.strictEqual(d.t.box.pfvOpenDrawer("aws"), false, "the read view has no picker to ask from");
  assert.strictEqual(d.t.box.pfvOpenDrawer("nonsense"), false);
  assert.strictEqual(d.st.started.length, 0);
  assert.strictEqual(d.drawer.hidden, true);
  assert.strictEqual(d.t.run("pfvState").drawer, false);
});

test("a token made from New service token… is a pending token row, one per name the server made", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t } = d;
  defineAfterRefresh(t, { tokens: [{ name: "pd-eu", env: ["PAGERDUTY_TOKEN"], hosts: [{ host: "api.eu.pagerduty.com", port: 443 }] }, { name: "pd-us", env: ["PAGERDUTY_TOKEN"], hosts: [{ host: "api.pagerduty.com", port: 443 }] }] });
  const flow = await openDrawerFrom(d, "New service token…");
  flow.opts.onCreated(["pd-eu", "pd-us"], "token");
  flow.opts.onClose();
  await settle();
  for (const n of ["pd-eu", "pd-us"]) {
    const row = rowFor(t, "access", "Token", n);
    assert.ok(row, n);
    assert.strictEqual(byCls(row, "pfv-miss").length, 0, n + " is listed by the time it is drawn");
  }
  assert.strictEqual(ownerRows(t).length, 1, "no GitHub owner was added");
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod", "pd-eu", "pd-us", "sentry-staging"]);
});

test("a GitHub App made from New GitHub App… is a new owner row with that App selected and the owner and repos left to the user", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t } = d;
  defineAfterRefresh(t, { apps: ["new-app"] });
  const flow = await openDrawerFrom(d, "New GitHub App…");
  const owners = ownerRows(t).length;
  flow.opts.onCreated(["new-app"], "app");
  flow.opts.onClose();
  await settle();
  assert.strictEqual(ownerRows(t).length, owners + 1);
  const g = t.run("pfvState").edits.access.values.gh;
  assert.deepStrictEqual(JSON.parse(JSON.stringify(g[g.length - 1])), { fresh: true, owner: "", pick: "app:new-app", repos: "" });
  assert.strictEqual(field(t, "gh:" + (g.length - 1) + ":pick").value, "app:new-app", "selected in the row's Sign in with");
  assert.strictEqual(Node.focused, field(t, "gh:" + (g.length - 1) + ":owner"), "focus is on the owner, the first thing the user fills in");
  // Left empty, the row is no change: Save sends no owner for it.
  await saveBlock(t, "access");
  assert.strictEqual(t.box.puts[0].github.owners.length, 1);
});

test("a GitHub personal access token made from New GitHub App… is a new owner row signing in with that token", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t } = d;
  defineAfterRefresh(t, { tokens: [{ name: "gh-pat-2", provider: "github", hosts: [{ host: "api.github.com", port: 443 }] }] });
  const flow = await openDrawerFrom(d, "New GitHub App…");
  flow.opts.onCreated(["gh-pat-2"], "token");
  flow.opts.onClose();
  await settle();
  const g = t.run("pfvState").edits.access.values.gh;
  assert.deepStrictEqual(JSON.parse(JSON.stringify(g[g.length - 1])), { fresh: true, owner: "", pick: "token:gh-pat-2", repos: "" });
  assert.strictEqual(rowFor(t, "access", "Token", "gh-pat-2"), undefined, "it is a GitHub owner, not a token row");
});

test("pfvAddRow takes the login a new GitHub owner signs in with, else the first one there is", async () => {
  const t = pickPage();
  await openPicker(t);
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "github", login: "token:gh-pat" }), true);
  assert.strictEqual(t.run("pfvState").edits.access.values.gh.pop().pick, "token:gh-pat");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "github", login: "app:later" }), true, "a login the lists do not hold yet stays selectable");
  assert.strictEqual(t.run("pfvState").edits.access.values.gh.pop().pick, "app:later");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "github", login: "nonsense" }), true);
  assert.strictEqual(t.run("pfvState").edits.access.values.gh.pop().pick, "app:acme-app", "not a login: the first there is, as before");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "github" }), true);
  assert.strictEqual(t.run("pfvState").edits.access.values.gh.pop().pick, "app:acme-app");
});

test("the names are listed before their rows are drawn, and a block that went meanwhile gets nothing", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  let release;
  t.box.refreshCredLists = () => new Promise((r) => { release = () => { t.box.awscEntries = t.box.awscEntries.concat([{ name: "lab", account_id: "555555555555", region: "eu-west-1" }]); r(); }; });
  await openDrawerFrom(d, "New AWS connection…");
  st.saved = ["lab"];
  t.box.pfvCloseDrawer();
  await settle();
  assert.strictEqual(rowFor(t, "access", "AWS", "lab"), undefined, "the lists are still being read");
  release();
  await settle();
  assert.strictEqual(byCls(rowFor(t, "access", "AWS", "lab"), "pfv-miss").length, 0);
  // The same, but the block is closed while the lists are read: its rows have nowhere to go.
  const e = drawerPage({ awscEntries: PICK_AWS });
  let release2;
  e.t.box.refreshCredLists = () => new Promise((r) => { release2 = r; });
  await openDrawerFrom(e, "New AWS connection…");
  e.st.saved = ["lab"];
  e.t.box.pfvCloseDrawer();
  clickBtn(blockOf(e.t, "access"), "Cancel");
  assert.strictEqual(byCls(e.t.els["pfv-in"], "pfv-editing").length, 0);
  release2();
  await settle();
  assert.strictEqual(byCls(e.t.els["pfv-in"], "pfv-editing").length, 0, "nothing reopened it");
  assert.strictEqual(e.t.run("pfvState").pending, false);
  // Opened again before the lists came back, the block is a new edit: the names are not put into it.
  const g = drawerPage({ awscEntries: PICK_AWS });
  let release3;
  g.t.box.refreshCredLists = () => new Promise((r) => { release3 = r; });
  await openDrawerFrom(g, "New AWS connection…");
  g.st.saved = ["lab"];
  g.t.box.pfvCloseDrawer();
  clickBtn(blockOf(g.t, "access"), "Cancel");
  clickBtn(blockOf(g.t, "access"), "Edit");
  release3();
  await settle();
  assert.strictEqual(rowFor(g.t, "access", "AWS", "lab"), undefined, "not the block the drawer was opened from");
  assert.strictEqual(g.t.run("pfvState").pending, false);
  // And a failed read of the lists still adds the row (it reads as missing, which is true to what the page knows).
  const f = drawerPage({ awscEntries: PICK_AWS });
  f.t.box.refreshCredLists = async () => { throw new Error("offline"); };
  await openDrawerFrom(f, "New AWS connection…");
  f.st.saved = ["lab"];
  f.t.box.pfvCloseDrawer();
  await settle();
  assert.ok(rowFor(f.t, "access", "AWS", "lab"));
});

test("every close empties the drawer's host and foot, hides it and its scrim, frees the page and gives focus back to + Add access", async () => {
  const closers = {
    "pfvCloseDrawer": (d) => d.t.box.pfvCloseDrawer(),
    "the scrim": (d) => d.scrim.onclick({ target: d.scrim }),
    "Esc": (d) => assert.strictEqual(d.t.box.pageLeaveHook("esc"), false),
    "the flow's own Cancel": (d) => d.st.started[0].opts.onClose(),
  };
  for (const [how, close] of Object.entries(closers)) {
    const d = drawerPage({ awscEntries: PICK_AWS });
    await openDrawerFrom(d, "New service token…");
    d.body.append(new Node("input"));
    assert.ok(d.head.children.length > 0 && d.body.children.length > 0 && d.foot.children.length > 0, how + ": drawn");
    close(d);
    await settle();
    assert.deepStrictEqual([d.head.children.length, d.body.children.length, d.foot.children.length], [0, 0, 0], how + ": what was typed does not linger in a hidden DOM");
    assert.strictEqual(d.drawer.hidden, true, how);
    assert.strictEqual(d.scrim.hidden, true, how);
    assert.strictEqual(d.t.run("pfvState").drawer, false, how);
    assert.strictEqual(d.t.box.pfvEscTarget(), "page", how);
    assert.deepStrictEqual(d.behind.map((n) => n.attrs.inert), [undefined, undefined, undefined], how + ": inert is lifted");
    assert.strictEqual(Node.focused, field(d.t, "add"), how + ": focus is back on the link that led here");
    assert.strictEqual(blockOf(d.t, "access").className.includes("pfv-editing"), true, how + ": the block is open");
  }
});

test("Esc with the drawer open closes the drawer only, the next Esc is the page's", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  const asked = recordAsks(t, false);
  await openDrawerFrom(d, "New AWS connection…");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false, "the page stays");
  assert.strictEqual(st.cancels, 1);
  assert.strictEqual(d.drawer.hidden, true);
  assert.strictEqual(t.run("pfvState").openBlock, "access", "the block is open still");
  assert.strictEqual(asked.length, 0);
  // A picker open under it is the next layer, then the page.
  clickBtn(blockOf(t, "access"), "+ Add access");
  assert.strictEqual(t.box.pfvEscTarget(), "picker");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  assert.strictEqual(t.box.pfvEscTarget(), "page");
  assert.strictEqual(t.box.pageLeaveHook("esc"), true, "nothing changed: the page may go");
});

test("closing by Esc, the scrim or the flow's own Cancel after saving 1 of 2 still adds the saved name, once", async () => {
  for (const how of ["Esc", "scrim", "crumb"]) {
    const d = drawerPage({ awscEntries: PICK_AWS });
    const { t, st } = d;
    defineAfterRefresh(t, { aws: [{ name: "lab-a", account_id: "555555555555", region: "eu-west-1" }] });
    await openDrawerFrom(d, "New AWS connection…");
    st.saved = ["lab-a"];
    if (how === "Esc") t.box.pageLeaveHook("esc");
    else if (how === "scrim") d.scrim.onclick({ target: d.scrim });
    else { st.cur = null; d.st.started[0].opts.onCreated(["lab-a"], "aws"); d.st.started[0].opts.onClose(); }
    await settle();
    assert.strictEqual(rowsOf(t, "access").filter((r) => (texts(r, "pfv-nm")[0] || "").startsWith("lab-a")).length, 1, how);
    assert.strictEqual(d.drawer.hidden, true, how);
  }
});

test("while a flow saves, a close is refused with a line that says why; once it has answered, the close goes through", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st, status } = d;
  const asked = recordAsks(t, true);
  await openDrawerFrom(d, "New AWS connection…");
  st.busy = true;
  assert.strictEqual(t.box.pfvCloseDrawer(), false);
  assert.strictEqual(d.drawer.hidden, false, "still open");
  assert.strictEqual(st.cancels, 0);
  assert.strictEqual(status.hidden, false);
  assert.ok(status.textContent.length > 0, "a short line says why");
  assert.strictEqual(t.box.pageLeaveHook("esc"), false);
  d.scrim.onclick({ target: d.scrim });
  assert.strictEqual(d.drawer.hidden, false, "neither Esc nor the scrim closed it");
  assert.strictEqual(st.drops, 0, "nothing was dropped under a save: its name would be lost");
  assert.strictEqual(t.run("pfvState").drawer, true);
  st.busy = false;
  assert.strictEqual(t.box.pfvCloseDrawer(), true);
  assert.strictEqual(d.drawer.hidden, true);
  assert.strictEqual(status.hidden, true, "the line goes with it");
  assert.strictEqual(status.textContent, "");
  assert.strictEqual(asked.length, 0);
});

test("a close with no flow to end (it was still reading the server) drops the flow, so it draws nothing into the emptied host", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  await openDrawerFrom(d, "New service token…");
  st.cur = null;
  assert.strictEqual(t.box.pfvCloseDrawer(), true);
  assert.strictEqual(st.drops, 1);
  assert.strictEqual(d.drawer.hidden, true);
  assert.deepStrictEqual([d.body.children.length, d.foot.children.length], [0, 0]);
});

test("another Settings tab, a session or a profile switch closes the drawer first, through the same path, then asks what it always asks", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  defineAfterRefresh(t, { aws: [{ name: "lab", account_id: "555555555555", region: "eu-west-1" }] });
  recordAsks(t, true);
  await openDrawerFrom(d, "New AWS connection…");
  st.saved = ["lab"];
  assert.strictEqual(t.box.pfvTabLeave("creds"), true, "nothing else holds changes: the tab may go once the drawer is closed");
  assert.strictEqual(d.drawer.hidden, true, "the drawer is gone");
  assert.strictEqual(st.cancels, 1, "through the flow's own Cancel");
  // Busy: the page does not go, and the answer is a promise of false (shell.js waits on one), not a bare false.
  const e = drawerPage({ awscEntries: PICK_AWS });
  recordAsks(e.t, true);
  await openDrawerFrom(e, "New AWS connection…");
  e.st.busy = true;
  const stay = e.t.box.pfvTabLeave("creds");
  assert.ok(stay && typeof stay.then === "function", "a promise");
  assert.strictEqual(await stay, false);
  assert.strictEqual(e.drawer.hidden, false);
  const close = e.t.box.pageLeaveHook("close");
  assert.strictEqual(await close, false, "closing the page waits for the save too");
  assert.strictEqual(e.drawer.hidden, false);
  e.st.busy = false;
  assert.strictEqual(await e.t.box.pageLeaveHook("close"), true, "answered: the drawer closes and the page may go (nothing was changed)");
  assert.strictEqual(e.drawer.hidden, true);
});

test("a forced close (the window crossed to a phone) takes the drawer with the page: nothing is asked, nothing waits", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  await openDrawerFrom(d, "New AWS connection…");
  st.busy = true;
  assert.strictEqual(t.box.pageLeaveHook("force"), true);
  assert.strictEqual(d.drawer.hidden, true);
  assert.strictEqual(d.scrim.hidden, true);
  assert.strictEqual(t.run("pfvState").drawer, false);
  assert.strictEqual(st.drops, 1, "dropped, not reported: the edit it would have added to is gone");
  assert.deepStrictEqual([d.body.children.length, d.foot.children.length], [0, 0]);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), []);
  assert.strictEqual(t.run("pfvKept"), null, "the block held no change: nothing is kept");
});

test("a forced close keeps what the drawer's flow had already created, as pending rows; the half-filled drawer form is lost", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st } = d;
  defineAfterRefresh(t, { aws: [{ name: "lab-a", account_id: "555555555555", region: "eu-west-1" }] });
  const first = await openDrawerFrom(d, "New AWS connection…");
  first.opts.onCreated(["lab-a"], "aws");
  await settle();
  assert.ok(rowFor(t, "access", "AWS", "lab-a"), "the created connection is a pending row of the block");
  st.busy = true;
  assert.strictEqual(t.box.pageLeaveHook("force"), true);
  assert.strictEqual(d.drawer.hidden, true);
  assert.deepStrictEqual([d.body.children.length, d.foot.children.length], [0, 0], "nothing typed in the drawer lingers");
  const k = keptOf(t);
  assert.strictEqual(k.edits[0].values.aws.find((e) => e.name === "lab-a").fresh, true);
  assert.deepStrictEqual(Object.keys(k.edits[0]).sort(), ["id", "init", "repair", "ui", "values"]);
  await t.box.pfvShow();
  assert.ok(rowFor(t, "access", "AWS", "lab-a"), "the row is back");
  assert.strictEqual(t.run("pfvState").pending, true);
  assert.strictEqual(t.run("pfvState").drawer, false, "the drawer is not");
  assert.strictEqual(d.drawer.hidden, true);
});

test("Tab cycles inside the open drawer, and a Tab from outside it goes in", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, drawer } = d;
  await openDrawerFrom(d, "New service token…");
  const keys = t.doc.listeners.keydown || [];
  assert.ok(keys.length > 0, "the page listens for Tab on the document, so it also holds when focus fell to the body");
  const press = (shift) => { let stopped = false; keys.forEach((f) => f({ key: "Tab", shiftKey: shift, preventDefault: () => { stopped = true; } })); return stopped; };
  const list = drawer.querySelectorAll("");
  const first = list[0], last = list[list.length - 1];
  assert.ok(list.length >= 3 && first !== last);
  last.focus();
  assert.strictEqual(press(false), true);
  assert.strictEqual(Node.focused, first, "past the last control is the first");
  assert.strictEqual(press(true), true);
  assert.strictEqual(Node.focused, last, "before the first is the last");
  const mid = list[1];
  mid.focus();
  assert.strictEqual(press(false), false, "a Tab inside is the browser's own");
  Node.focused = null;
  assert.strictEqual(press(false), true);
  assert.strictEqual(Node.focused, first, "from the page behind, into the drawer");
  Node.focused = field(t, "add");
  assert.strictEqual(press(true), true);
  assert.strictEqual(Node.focused, last);
  // Closed, it leaves Tab alone.
  t.box.pfvCloseDrawer();
  Node.focused = null;
  assert.strictEqual(press(false), false);
  // A question on screen is not the drawer's to steal Tab from.
  const e = drawerPage({ awscEntries: PICK_AWS });
  await openDrawerFrom(e, "New service token…");
  e.t.els["ask-modal"] = { open: true };
  Node.focused = null;
  let stopped = false;
  (e.t.doc.listeners.keydown || []).forEach((f) => f({ key: "Tab", shiftKey: false, preventDefault: () => { stopped = true; } }));
  assert.strictEqual(stopped, false);
});

test("focus goes into the drawer when it opens: the first control after the crumb, else the drawer itself", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  await openDrawerFrom(d, "New service token…");
  const inputs = d.body.all((n) => n.tag === "input");
  assert.strictEqual(Node.focused, inputs[0], "not the crumb, which would close the drawer on Enter");
  // A flow that has drawn nothing yet (it is reading the server): the drawer takes focus, so Esc and Tab are already its own.
  const e = drawerPage({ awscEntries: PICK_AWS });
  e.t.box.credTokenAdd = (g, s, opts) => { e.st.started.push({ kind: "token", opts }); e.st.cur = opts; };
  await openDrawerFrom(e, "New service token…");
  assert.strictEqual(Node.focused, e.drawer);
  assert.strictEqual(e.t.box.pfvEscTarget(), "drawer");
});

test("the drawer's markup: an aside after #manage inside the settings modal, not a .dbd or .dft, hidden until opened", () => {
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const modal = html.slice(html.indexOf('<dialog id="settings-modal"'), html.indexOf("</dialog>", html.indexOf('<dialog id="settings-modal"')));
  const at = modal.indexOf('<aside id="cred-drawer"');
  assert.ok(at > modal.indexOf('id="manage"'), "after #manage");
  assert.ok(modal.indexOf('id="cred-scrim"') > 0, "the scrim is in the modal too");
  const tag = modal.slice(at, modal.indexOf(">", at) + 1);
  assert.match(tag, /\bhidden\b/);
  assert.match(tag, /role="dialog"/);
  assert.match(tag, /aria-modal="true"/);
  assert.match(tag, /tabindex="-1"/);
  assert.match(tag, /aria-label="[^"]+"/);
  assert.doesNotMatch(tag, /class="[^"]*\b(dbd|dft)\b/, "selectSettingsTab hides every .dbd and .dft that is not its tab");
  const aside = modal.slice(at, modal.indexOf("</aside>", at));
  assert.match(aside, /id="cred-drawer-body"/);
  assert.match(aside, /id="cred-drawer-foot"/);
  assert.match(aside, /id="cred-drawer-status"[^>]*role="status"[^>]*hidden/);
});

// --- Task 15 gate fix (R67, R68) -----------------------------------------------------------------------------------------

test("the busy line goes as soon as the save has answered, whether or not the flow went on", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  const { t, st, status } = d;
  const flow = await openDrawerFrom(d, "New AWS connection…");
  st.busy = true;
  assert.strictEqual(t.box.pfvCloseDrawer(), false);
  assert.strictEqual(status.hidden, false);
  assert.ok(status.textContent.length > 0);
  // The save is over and the flow stays open (a row was refused): the host is told, and the line goes.
  st.busy = false;
  flow.opts.onIdle();
  assert.strictEqual(status.hidden, true);
  assert.strictEqual(status.textContent, "");
  assert.strictEqual(d.drawer.hidden, false, "the drawer is open still");
  // Idle with nothing said is harmless.
  flow.opts.onIdle();
  assert.strictEqual(status.hidden, true);
  // A late answer for a drawer that has gone does not touch a new one's line.
  t.box.pfvCloseDrawer();
  const again = await openDrawerFrom(d, "New service token…");
  again.opts.onIdle();
  flow.opts.onIdle();
  assert.strictEqual(status.hidden, true);
});

test("the focus trap reaches a summary (the AWS Advanced fold, the App's help)", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  await openDrawerFrom(d, "New AWS connection…");
  assert.ok(d.drawer.selectors.length > 0);
  assert.ok(d.drawer.selectors.every((sel) => /(^|,)\s*summary\b/.test(sel)), "the selector lists summary: " + d.drawer.selectors[0]);
});

test("the header band is part of the drawer's markup, above the body", () => {
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const aside = html.slice(html.indexOf('<aside id="cred-drawer"'), html.indexOf("</aside>", html.indexOf('<aside id="cred-drawer"')));
  const at = (id) => aside.indexOf('id="' + id + '"');
  assert.ok(at("cred-drawer-head") > 0, "the header");
  assert.ok(at("cred-drawer-head") < at("cred-drawer-body") && at("cred-drawer-body") < at("cred-drawer-status") && at("cred-drawer-status") < at("cred-drawer-foot"), "head, body, status, foot");
});

test("the first control the drawer focuses is in the body, never the header's crumb link", async () => {
  const d = drawerPage({ awscEntries: PICK_AWS });
  await openDrawerFrom(d, "New service token…");
  assert.ok(d.body.contains(Node.focused), "in the body");
  assert.ok(!d.head.contains(Node.focused));
});

// --- A block in edit is its own card (UI plan 4 Task 4; frame M2.2, digest-design §A3, §B3) ----------------------------------------
// settings-shell.test.js pins the values; these pin the markup: which element holds which, in which order, with which kit classes.

test("while a block is open, Save is the only primary and Start session is secondary", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const root = t.els["pfv-in"];
  const primaries = () => root.all((n) => classesOf(n).includes("btn-primary")).map((n) => n.textContent);
  assert.deepStrictEqual(primaries(), ["Start session"], "the overview: Start session");
  edit(t, "folder");
  assert.deepStrictEqual(primaries(), ["Save"], "a block in edit: Save, and nothing else");
  assert.deepStrictEqual(classesOf(byText(root, "button", "Start session")[0]), ["btn"], "Start session steps down to a secondary");
  assert.strictEqual(root.all((n) => classesOf(n).includes("pfv-btn-primary")).length, 0, "no second button system");
  clickBtn(blockOf(t, "folder"), "Cancel");
  assert.deepStrictEqual(primaries(), ["Start session"], "closed: Start session is the primary again");
  assert.strictEqual(t.box.pfvHeaderPrimary({ readOnly: false, editing: true }), "none");
  assert.strictEqual(t.box.pfvHeaderPrimary({ readOnly: false, editing: false }), "start");
});

test("the block foot: a top-bordered row with the status line, then Cancel (secondary) and Save (primary)", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  const runs = blockOf(t, "access");
  const foot = byCls(runs, "pfv-foot");
  assert.strictEqual(foot.length, 1);
  assert.strictEqual(foot[0].parent, runs, "the foot is the block's own last row, so the card's whole width is its");
  assert.strictEqual(runs.children[runs.children.length - 1], foot[0]);
  const kids = foot[0].children.filter((c) => c instanceof Node);
  assert.deepStrictEqual(kids.map((c) => [c.tag, c.textContent]), [["div", "Saving gives the next session a new box. Running sessions keep theirs."], ["button", "Cancel"], ["button", "Save"]], "status, Cancel, Save: Save is last");
  assert.deepStrictEqual(classesOf(kids[0]), ["pfv-status"]);
  assert.strictEqual(kids[0].getAttribute("role"), "status");
  assert.deepStrictEqual(texts(foot[0], "pfv-fnote"), ["Saving gives the next session a new box. Running sessions keep theirs."], "§A3: a box profile says what saving costs");
  assert.deepStrictEqual(classesOf(kids[1]), ["btn"], "Cancel is a secondary: never ghost, never primary");
  assert.deepStrictEqual(classesOf(kids[2]), ["btn", "btn-primary"], "Save is the primary");
  assert.strictEqual(byCls(foot[0], "pfv-fbtns").length, 0, "no wrapper: the foot is the kit's flat row");
  // Cancel is Discard once something changed, and still a plain .btn.
  tick(t, "egress_open", true);
  const dis = byText(runs, "button", "Discard")[0];
  assert.deepStrictEqual(classesOf(dis), ["btn"]);
  assert.strictEqual(byText(runs, "button", "Cancel").length, 0);
  // Save as host… (the Folder block, Host picked): the same button, red on clear (.pfv-btn-host), still the one .btn-primary of the view.
  clickBtn(runs, "Discard");
  edit(t, "folder");
  segBtn(t, "host").click();
  const asHost = byText(blockOf(t, "folder"), "button", "Save as host…")[0];
  assert.deepStrictEqual(classesOf(asHost).sort(), ["btn", "btn-primary", "pfv-btn-host"]);
  assert.strictEqual(byCls(t.els["pfv-in"], "btn-primary").length, 1);
});

test("the edited block renders as its own card: the blocks before, the editing one, the blocks after", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  const root = t.els["pfv-in"];
  const ids = (sheet) => sheet.children.map((b) => b.dataset.block);
  assert.strictEqual(byCls(root, "pfv-sheet").length, 1, "read view: one card");
  edit(t, "access");
  const sheets = byCls(root, "pfv-sheet");
  assert.deepStrictEqual(sheets.map(ids), [["folder"], ["access"], ["login", "more"]]);
  assert.strictEqual(blockOf(t, "access").parent, sheets[1], "the editing section sits alone in its card");
  assert.strictEqual(byCls(sheets[1], "pfv-foot").length, 1, "its foot is inside that card");
  assert.deepStrictEqual(sheets.map((s) => s.parent), [root, root, root], "the three cards are siblings, in order, on the page");
  // The first block and the last block: two cards, the editing one at the end it is at.
  clickBtn(blockOf(t, "access"), "Cancel");
  edit(t, "folder");
  assert.deepStrictEqual(byCls(root, "pfv-sheet").map(ids), [["folder"], ["access", "login", "more"]]);
  clickBtn(blockOf(t, "folder"), "Cancel");
  edit(t, "more");
  assert.deepStrictEqual(byCls(root, "pfv-sheet").map(ids), [["folder", "access", "login"], ["more"]]);
  assert.strictEqual(blockOf(t, "more").parent, byCls(root, "pfv-sheet")[1]);
  clickBtn(blockOf(t, "more"), "Cancel");
  assert.deepStrictEqual(byCls(root, "pfv-sheet").map(ids), [["folder", "access", "login", "more"]], "closed: one card again");
});

test("two blocks open at once are two cards: a refusal opens a second form under the first", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  t.run("pfvOpenRepair('access')");
  t.run("pfvRender()");
  const sheets = byCls(t.els["pfv-in"], "pfv-sheet");
  assert.deepStrictEqual(sheets.map((s) => s.children.map((b) => b.dataset.block)), [["folder"], ["access"], ["login"], ["more"]]);
});

test("the foot of a block in a narrow card is still the last child of its section, whichever block it is", async () => {
  for (const id of ["folder", "access", "login", "more"]) {
    const t = page();
    await t.box.pfvShow("aws-ops");
    edit(t, id);
    const sec = blockOf(t, id);
    const parts = sec.children.filter((c) => c instanceof Node).map((c) => classesOf(c)[0]);
    assert.deepStrictEqual(parts.slice(-2), ["pfv-body", "pfv-foot"], id + ": the body, then the foot");
    assert.strictEqual(parts[0], "pfv-label", id + ": the label first");
  }
});

test("the page has no button system of its own left: no Switch to box, every button is the kit's", async () => {
  const t = page();
  await t.box.pfvShow("runbook-host");
  assert.strictEqual(byText(t.els["pfv-in"], "button", "Switch to box").length, 0, "the Host choice is the Folder block's");
  assert.strictEqual(t.box.pfvSwitchToBox, undefined);
  assert.strictEqual(t.els["pfv-in"].all((n) => classesOf(n).some((c) => /^pfv-btn(-|$)/.test(c) && c !== "pfv-btn-host")).length, 0);
});

test("profile field labels and controls are the kit's look under the page's own classes: the segmented control is the kit .seg", async () => {
  const t = page();
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  const effort = field(t, "options.effort");
  assert.deepStrictEqual(classesOf(effort), ["seg", "pfv-seg"], "Effort is a .seg of buttons, one per level");
  assert.deepStrictEqual(effort.children.filter((c) => c instanceof Node).map((b) => b.textContent), ["low", "medium", "high", "xhigh", "max"]);
  assert.strictEqual(effort.parent.tag, "fieldset");
  assert.deepStrictEqual(classesOf(effort.parent), ["pfv-field"]);
});

test("workspace mode choices are two option cards in one fieldset: the kit's .opt-card, the chosen one is-on", async () => {
  const t = page();
  await openCopy(t);
  const ws = blockOf(t, "more");
  const cards = byCls(ws, "pfv-card");
  assert.strictEqual(cards.length, 2);
  assert.strictEqual(cards[0].parent, cards[1].parent, "one fieldset holds both, so one grid puts them side by side");
  assert.deepStrictEqual(classesOf(cards[0].parent), ["pfv-field", "pfv-choice"]);
  assert.deepStrictEqual(cards.map((c) => classesOf(c)), [["opt-card", "pfv-card", "is-on"], ["opt-card", "pfv-card"]], "folder is chosen on a profile that works in its folder");
  pickMode(t, "copy");
  assert.deepStrictEqual(byCls(blockOf(t, "more"), "pfv-card").map((c) => classesOf(c).includes("is-on")), [false, true]);
});

// Fix round 1 (Task 4 review): .pfv-choice is a two-column grid of option cards, so a hint put in the fieldset beside the cards would be a grid cell
// of its own. settings-shell.test.js pins the rule that spans anything that is not a card across the row; this pins that the hints ARE direct
// children of the fieldset, the thing that rule matches, and that nothing but cards and hints is in there.
test("a hint in the New profile's 'Where it runs' fieldset is a direct child of the choice grid, beside no card", async () => {
  const isCard = (n) => classesOf(n).includes("pfv-card");
  const fieldsetOf = (t) => byCls(rootOf(t), "pfv-choice")[0];
  const cells = (fs) => fs.children.filter((c) => c instanceof Node && c.tag !== "legend");
  // Duplicate of a private copy: one Box card (no host card) and the sentence that says why, which must not sit in the second column.
  const t = clonePage();
  await t.box.pfvShow("gitops-clone");
  await dupFromMenu(t);
  const fs = fieldsetOf(t);
  assert.strictEqual(fs.tag, "fieldset");
  assert.deepStrictEqual(cells(fs).map((c) => [isCard(c), c.tag, classesOf(c)[0]]), [[true, "label", "opt-card"], [false, "p", "pfv-hint"]], "one card, then the hint, as direct children");
  assert.strictEqual(cells(fs)[1].textContent, "A private copy needs a box.");
  assert.strictEqual(cells(fs)[1].parent, fs, "a direct child: `.pfv-choice > :not(.pfv-card)` matches it");
  // Duplicate of a box profile with host chosen: the two cards and nothing else (the "host cannot hold" sentence was false once Host may hold credentials).
  const n = page();
  await n.box.pfvShow("aws-ops");
  await dupFromMenu(n);
  pickTier(n, "host");
  const nfs = fieldsetOf(n);
  assert.deepStrictEqual(cells(nfs).map((c) => [isCard(c), c.tag]), [[true, "label"], [true, "label"]]);
  // Every fieldset the page draws as a choice holds only cards, hints and (not a grid item) its legend: nothing else can need the row.
  for (const root of [rootOf(t), rootOf(n)]) for (const c of byCls(root, "pfv-choice")) {
    assert.deepStrictEqual(c.children.filter((x) => x instanceof Node && !isCard(x) && x.tag !== "legend").map((x) => classesOf(x)[0]), c.children.filter((x) => x instanceof Node && classesOf(x)[0] === "pfv-hint").map(() => "pfv-hint"));
  }
});

// Task 2 (#340 S4): a section, a row and an Advanced entry say which tier they apply to, in words, as a neutral tag after the label or name.
// #414 spec §8: the "Applies to Box/Host" tags are gone, pfvAppliesTag and every caller with them.
test("no Applies to tag anywhere: pfvAppliesTag is gone from every page script", () => {
  const t = page();
  assert.strictEqual(t.run("typeof pfvAppliesTag"), "undefined");
  const users = fs.readdirSync(STATIC).filter((f) => f.endsWith(".js") && /pfvAppliesTag/.test(fs.readFileSync(path.join(STATIC, f), "utf8")));
  assert.deepStrictEqual(users, []);
  const row = { kind: "Starting environment", name: "clean", sub: "", scope: "No secrets", tag: "", missing: false, applies: "host" };
  assert.strictEqual(byCls(t.box.pfvDrawRow(row, []), "pfv-applies").length, 0, "a row that still says applies draws nothing for it");
  const css = fs.readFileSync(path.join(STATIC, "desktop.css"), "utf8");
  assert.ok(!/pfv-applies|pfv-hostalt/.test(css), "and their rules went with them");
});

// --- Hints that say what each choice does (#341 P1 item 2, 3, 6, 7, the `default` login, the Save warning) -----------------

const hintsOf = (node) => texts(node, "pfv-hint");

test("variables say they are saved as plain text", async () => {
  const t = page();
  await openAdv(t, "aws-ops");
  const line = hintsOf(advOf(t)).find((h) => h.includes("plain text"));
  assert.ok(line, "a hint says plain text: " + JSON.stringify(hintsOf(advOf(t))));
  assert.ok(line.includes("Credentials"), line);
  // The line stays with a stored variable and a stored secret in the list.
  const set = page(WITH_STORE);
  await openAdv(set, "aws-ops", { env: { LOG_LEVEL: "debug" }, secrets: ["OLD_TOKEN"] });
  assert.ok(hintsOf(advOf(set)).some((h) => h.includes("plain text") && h.includes("Credentials")));
});

test("base choice says what it does", async () => {
  const t = page();
  await openAdv(t, "runbook-host");
  const lines = t.run("PFA_BASE_LINES");
  assert.deepStrictEqual(Object.keys(lines).sort(), ["clean", "inherit", "login"]);
  for (const base of ["inherit", "clean", "login"]) {
    field(t, "base").value = base; field(t, "base").onchange();
    const now = field(t, "base").parent;
    // These profiles run claude: the inherit line carries the Claude login clause.
    assert.deepStrictEqual(hintsOf(now), [lines[base] + (base === "inherit" ? t.run("PFA_INHERIT_CLAUDE") : "")], base);
  }
  // What each line says is what the launcher does (launcher.go baseEnv, curatedBase, argv).
  assert.match(lines.inherit, /^Everything in the CuliBox service's environment/);
  assert.match(lines.inherit, /CuliBox's own variables/);
  assert.ok(lines.clean.includes("PATH, HOME, USER, LOGNAME, SHELL, LANG and LC_*"), lines.clean);
  assert.ok(!/TERM/.test(lines.clean), "clean does not copy TERM");
  assert.match(lines.login, /startup files/);
  // A base the page does not know (kept as stored) has no line.
  const odd = page();
  await openAdv(odd, "runbook-host", { base: "weird" });
  assert.deepStrictEqual(hintsOf(field(odd, "base").parent), []);
  // A box profile says it too; the "Applies to Host" chip is the field's own.
  const b = page();
  await openAdv(b, "aws-ops", { base: "clean" });
  assert.deepStrictEqual(hintsOf(field(b, "base").parent), [b.run("PFA_BASE_LINES").clean]);
});

const openDomainRow = async (t, name, doc) => {
  if (doc) t.box.docs[name] = Object.assign({}, DOCS[name], doc);
  await t.box.pfvShow(name);
  clickBtn(blockOf(t, "access"), "+ Add access");
  const sub = texts(optBtn(t, "access", "Website"), "pfv-opt-s")[0];
  optBtn(t, "access", "Website").click();
  const input = field(t, "domain:0");
  return { sub, input, row: input.parent.parent };
};

test("domain row says it has no effect without a binding, dimmed and still editable", async () => {
  const t = page();
  const d = await openDomainRow(t, "infra-terraform");
  assert.ok(d.sub.includes("no effect"), d.sub);
  assert.ok(d.sub.includes("HTTPS"), d.sub);
  assert.ok(hintsOf(d.row).join(" ").includes("no effect"), "the row says it too");
  assert.ok(d.row.className.split(/\s+/).includes("pfv-off"), "drawn with the .pfv-off pattern");
  assert.strictEqual(d.input.disabled, false);
  // Still editable: typing counts as a change and saves.
  d.input.value = "api.example.net"; d.input.oninput();
  assert.strictEqual(unsavedNote(t).hidden, false);
  assert.strictEqual(await clickBtn(blockOf(t, "access"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.net"]);
  // A Host project with no binding: the same, no effect yet (saving it moves New session to Box, and the box reaches any host anyway).
  const h = page();
  const dh = await openDomainRow(h, "runbook-host");
  assert.ok(dh.sub.includes("no effect"), dh.sub);
  assert.strictEqual(hintsOf(dh.row).join(" "), h.run("PFV_DOMAIN_NO_EFFECT"));
  assert.strictEqual(dh.input.getAttribute("title"), h.run("PFC_DOMAIN_FORM"));
  assert.ok(dh.row.className.includes("pfv-off"));
  // A Host project that holds a token: the domain works once it is in a box, and saving it puts it there (R21: never refused).
  const hb = page();
  const dhb = await openDomainRow(hb, "runbook-host", { tokens: ["grafana-prod"] });
  assert.ok(dhb.sub.includes(hb.run("PFV_DOMAIN_NEEDS_BOX")) && !dhb.sub.includes("no effect"), dhb.sub);
  assert.strictEqual(hintsOf(dhb.row).join(" "), hb.run("PFV_DOMAIN_NEEDS_BOX"));
  assert.ok(!dhb.row.className.includes("pfv-off"));
  // A bound profile says neither: its one line is the website example (F12).
  const b = page();
  const db = await openDomainRow(b, "infra-terraform", { tokens: ["grafana-prod"] });
  assert.ok(!db.sub.includes("no effect"), db.sub);
  assert.ok(!hintsOf(db.row).join(" ").includes("no effect"));
  assert.ok(!db.row.className.split(/\s+/).includes("pfv-off"));
  assert.strictEqual(hintsOf(db.row).join(" "), "A website, e.g. api.example.com or *.example.com.");
});

test("pfcBound is the server's rule (AgentConfig.EgressWarning): aws, aws_connections, github, tokens; an open Cloud draft replaces the saved fields", async () => {
  const t = page();
  const bound = (doc, rec) => t.box.pfcBound(doc, rec || null);
  assert.strictEqual(bound({}), false);
  assert.strictEqual(bound({ aws_connections: [] , tokens: [] }), false);
  assert.strictEqual(bound({ aws: { role_arn: "arn:aws:iam::1:role/x" } }), true);
  assert.strictEqual(bound({ aws_connections: ["prod-read"] }), true);
  assert.strictEqual(bound({ github: { owners: [{ owner: "culiops", app: "acme-app", repos: ["a"] }] } }), true);
  assert.strictEqual(bound({ tokens: ["grafana-prod"] }), true);
  assert.strictEqual(bound({ github_owners: ["culiops"] }), false, "the list view's key is not the profile's");
  // The open Cloud block: removing the one token unbinds, adding one binds.
  const c = cloudPage();
  await c.box.pfvShow("aws-ops");
  c.box.docs["aws-ops"] = Object.assign({}, CLOUD_DOC);
  edit(c, "access");
  const rec = c.run("pfvState").edits.access;
  assert.strictEqual(c.box.pfcBound(CLOUD_DOC, rec), true);
  rec.values.aws.forEach((e) => { e.removed = true; });
  rec.values.tokens.forEach((e) => { e.removed = true; });
  rec.values.gh.forEach((e) => { e.removed = true; });
  assert.strictEqual(c.box.pfcBound(CLOUD_DOC, rec), false, "everything removed in the draft");
  assert.strictEqual(c.box.pfcBound(CLOUD_DOC, null), true, "the saved profile still holds it");
  rec.values.tokens.push({ name: "grafana-prod", fresh: true });
  assert.strictEqual(c.box.pfcBound(CLOUD_DOC, rec), true);
  // The old-style inline AWS setting counts until the draft removes it.
  const legacy = { aws: { role_arn: "arn:aws:iam::1:role/x" } };
  rec.values.tokens = [];
  rec.values.legacy = {};
  assert.strictEqual(c.box.pfcBound(legacy, rec), true);
  rec.values.legacy = { removed: true };
  assert.strictEqual(c.box.pfcBound(legacy, rec), false);
});

test("Folder it can read names the secret patterns", async () => {
  const t = page();
  await t.box.pfvShow("infra-terraform");
  clickBtn(blockOf(t, "access"), "+ Add access");
  const sub = texts(optBtn(t, "access", "Folder"), "pfv-opt-s")[0];
  for (const p of [".env", "*.pem", "*.key", "id_*", "credentials*", "*.tfstate", "*.tfvars", "kubeconfig", "similar"]) assert.ok(sub.includes(p), p + " in: " + sub);
  assert.ok(sub.includes("Read only"), sub);
});

// #384: the Agent block says which login a box uses; with no token it offers the paste in place, for the profile shown.
test("Claude login: one line for both tiers; with no login for a box it ends with Paste a token, which mounts the paste in place and writes nothing (#384)", async () => {
  const noTok = (over, name) => page({ profiles: [PROFILES[0], PROFILES[1], view(name || "infra-terraform", Object.assign({ box_claude_credential: "no" }, over)), PROFILES[3]] });
  const t = noTok();
  const mounts = [];
  t.box.boxLoginMount = async (host, opts) => { mounts.push({ host, opts }); };
  await t.box.pfvShow("infra-terraform");
  const login = () => blockOf(t, "login");
  assert.deepStrictEqual(texts(login(), "pfv-main"), ["default · your login on Host; a box has no login · Paste a token"]);
  const link = byText(login(), "button", "Paste a token");
  assert.strictEqual(link.length, 1);
  assert.ok(link[0].className.includes("pfv-token"));
  assert.strictEqual(link[0].parent, byCls(login(), "pfv-main")[0], "in the line, at its end");
  assert.strictEqual(byCls(login(), "pfv-token-slot").length, 1, "an empty slot sits under the line");
  assert.strictEqual(byCls(login(), "pfv-token-slot")[0].children.length, 0);
  const puts = t.calls.length;
  link[0].click();
  assert.strictEqual(mounts.length, 1);
  assert.strictEqual(mounts[0].host, byCls(login(), "pfv-token-slot")[0]);
  assert.strictEqual(mounts[0].opts.rememberFor, "infra-terraform", "the project shown: the line speaks for its next box session");
  assert.strictEqual(t.calls.slice(puts).filter((c) => /put|save/i.test(c)).length, 0, "the project is never written");
  // Cancel empties the slot; saved repaints the page.
  const slot = byCls(login(), "pfv-token-slot")[0];
  slot.append(new Node("span"));
  mounts[0].opts.onCancel();
  assert.strictEqual(slot.children.length, 0);
  const orig = t.box.pfvRender;
  const store = {};
  t.box.localStorage = { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); } };
  t.box.accountsCache = [{ name: "claude-box", provider: "claude", login_state: "token", token_secret: "ACCT_CLAUDE_BOX_TOKEN" }];
  t.box.boxLoginRememberWrite("infra-terraform", "claude-box");
  let renders = 0;
  t.box.pfvRender = () => { renders++; return orig(); };
  mounts[0].opts.onSaved("claude-box");
  assert.strictEqual(renders, 1);
  t.box.pfvRender = orig;
  t.box.pfvRender();
  assert.deepStrictEqual(texts(login(), "pfv-main"), ["claude-box (token) · works on Host and in a box"], "the account the next New session signs in with");
  assert.strictEqual(byText(login(), "button", "Paste a token").length, 0, "the token line replaced the paste link");
  // With a token in the project's secrets: the line says where it comes from and offers nothing.
  const y = noTok({ box_claude_credential: "yes", secrets: ["CLAUDE_CODE_OAUTH_TOKEN"] });
  await y.box.pfvShow("infra-terraform");
  assert.deepStrictEqual(texts(blockOf(y, "login"), "pfv-main"), ["default · your login on Host; a box uses the token from this project's secrets"]);
  // A Host project has the same line: it can start in a box too (#359).
  const h = page({ profiles: [PROFILES[0], PROFILES[1], PROFILES[2], view("runbook-host", { runtime: "host", box_claude_credential: "no" })] });
  await h.box.pfvShow("runbook-host");
  assert.deepStrictEqual(texts(blockOf(h, "login"), "pfv-main"), ["default · your login on Host; a box has no login · Paste a token"]);
  // A named account: its own line from the account list, no paste.
  const w = noTok({ account: "work" });
  w.box.accountsCache = [{ name: "work", login_state: "token" }];
  w.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { account: "work" });
  await w.box.pfvShow("infra-terraform");
  assert.deepStrictEqual(texts(blockOf(w, "login"), "pfv-main"), ["work (token) · works on Host and in a box"]);
  // A config.json project can be read, not changed: no paste.
  const r = page({ profiles: [view("claude", { editable: false, source: "config", runtime: "host", box_claude_credential: "no" }), PROFILES[1]] });
  await r.box.pfvShow("claude");
  assert.strictEqual(byText(blockOf(r, "login"), "button", "Paste a token").length, 0);
});

test("default has no Claude token for boxes", async () => {
  const noLogin = (over) => page({ profiles: [PROFILES[0], PROFILES[1], view("infra-terraform", Object.assign({ box_claude_credential: "no" }, over)), PROFILES[3]] });
  const hint = (t) => hintsOf(field(t, "account").parent).join("");
  const t = noLogin();
  await t.box.pfvShow("infra-terraform");
  edit(t, "login");
  assert.ok(hint(t).startsWith("default has no Claude token for boxes. A box will ask you to log in, and that login stays only in that box."), hint(t));
  assert.ok(hint(t).includes("Agent accounts"), "the existing line stays");
  // Host tier: a host session reads ~/.claude, so there is nothing to say.
  const h = page({ profiles: [PROFILES[0], PROFILES[1], PROFILES[2], view("runbook-host", { runtime: "host", box_claude_credential: "no" })] });
  await h.box.pfvShow("runbook-host");
  edit(h, "login");
  assert.ok(!hint(h).includes("no Claude token"), hint(h));
  // A token account: it has one. An account with no token is said too, by its own name (the fixture's `work` has no login_state).
  const nt = noLogin({ account: "work" });
  nt.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { account: "work" });
  await nt.box.pfvShow("infra-terraform");
  edit(nt, "login");
  assert.ok(hint(nt).startsWith("work has no Claude token for boxes."), hint(nt));
  const w = noLogin({ account: "work" });
  w.box.accountsCache = [{ name: "work", login_state: "token" }];
  w.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { account: "work" });
  await w.box.pfvShow("infra-terraform");
  edit(w, "login");
  assert.ok(!hint(w).includes("no Claude token"), hint(w));
  // A profile that carries a Claude token secret has a login, so the sentence would be false.
  const y = noLogin({ box_claude_credential: "yes" });
  await y.box.pfvShow("infra-terraform");
  edit(y, "login");
  assert.ok(!hint(y).includes("no Claude token"), hint(y));
  // Nothing known (no source wired, or a profile not yet answered): nothing is claimed.
  const n = page();
  await n.box.pfvShow("infra-terraform");
  edit(n, "login");
  assert.ok(!hint(n).includes("no Claude token"), hint(n));
});

test("unresolved secret warning reads plainly", async () => {
  const t = page();
  t.box.putReply = { warnings: ['secret "GONE" is not found in any configured secret source; a session with this profile will refuse to start'] };
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await clickBtn(blockOf(t, "more"), "Save");
  const w = texts(t.els["pfv-in"], "pfv-warn");
  assert.strictEqual(w.length, 1);
  assert.ok(w[0].includes("GONE"), w[0]);
  assert.ok(!/secret_sources/.test(w[0]), "no config key");
  assert.match(w[0], /refuse to start/);
});

test("a stored domain on an unbound profile is dimmed and says it has no effect, in the editor and in the read view; on a bound profile neither", async () => {
  const off = (n) => n.className.split(/\s+/).includes("pfv-off");
  const domainRow = (t, id) => rowsOf(t, id).find((r) => texts(r, "pfv-k")[0] === "Website");
  const unbound = (over) => {
    const t = page({ profiles: [PROFILES[0], PROFILES[1], view("infra-terraform", { egress_allow: ["api.example.com"], network: "open" }), PROFILES[3]] });
    t.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { egress_allow: ["api.example.com"] }, over);
    return t;
  };
  const t = unbound();
  await t.box.pfvShow("infra-terraform");
  // Read view: the Websites row says what the box reaches, which is any public website until it holds credentials.
  assert.ok(texts(blockOf(t, "access"), "pfv-aval").includes("Any public website (a list starts once it holds credentials)"));
  // Editor: still editable (Remove works, the save sends the list).
  edit(t, "access");
  let row = domainRow(t, "access");
  assert.ok(off(row), "editor row is dimmed");
  assert.ok(texts(row, "pfv-hint").join(" ").includes("no effect"));
  const rm = byCls(row, "pfv-rmbtn")[0];
  assert.strictEqual(rm.disabled, false);
  rm.click();
  assert.ok(domainRow(t, "access").className.includes("pfv-removed"), "Remove still works");
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.ok(!t.box.puts[0].egress_allow || t.box.puts[0].egress_allow.length === 0, "the removed domain is not sent");
  // Bound profile (a token): neither, in either view.
  const b = page({ profiles: [PROFILES[0], PROFILES[1], view("infra-terraform", { egress_allow: ["api.example.com"], tokens: ["grafana-prod"], network: "allowlist" }), PROFILES[3]] });
  b.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], { egress_allow: ["api.example.com"], tokens: ["grafana-prod"] });
  await b.box.pfvShow("infra-terraform");
  assert.ok(texts(blockOf(b, "access"), "pfv-aval").includes("the built-in list + 1 more: api.example.com"));
  edit(b, "access");
  assert.ok(!off(domainRow(b, "access")) && !texts(domainRow(b, "access"), "pfv-hint").join(" ").includes("no effect"));
});

test("a stored domain on a Host project that holds credentials says saving it makes New session open on Box (R21), in the editor", async () => {
  const domainRow = (t, id) => rowsOf(t, id).find((r) => texts(r, "pfv-k")[0] === "Website");
  const t = page({ profiles: [PROFILES[0], PROFILES[1], PROFILES[2], view("runbook-host", { runtime: "host", egress_allow: ["api.example.com"], tokens: ["grafana-prod"] })] });
  t.box.docs["runbook-host"] = Object.assign({}, DOCS["runbook-host"], { egress_allow: ["api.example.com"], tokens: ["grafana-prod"] });
  await t.box.pfvShow("runbook-host");
  assert.ok(texts(blockOf(t, "access"), "pfv-aval").includes("the built-in list + 1 more: api.example.com"), "the read view's Websites row");
  edit(t, "access");
  const row = domainRow(t, "access");
  assert.ok(!row.className.split(/\s+/).includes("pfv-off"), "it works once the project is in a box: not dimmed");
  const line = t.run("PFV_DOMAIN_NEEDS_BOX");
  assert.deepStrictEqual(texts(row, "pfv-hint"), [line]);
  assert.strictEqual(line, "A website works in a box: saving it makes New session open on Box.");
  assert.ok(!/refused|Runs in/.test(line), "the save is not refused any more, and Runs in is gone");
});

test("the inherit line is true for a non-default Claude login too, and only a claude command gets that clause", async () => {
  const t = page();
  const base = t.run("PFA_BASE_LINES").inherit;
  const clause = t.run("PFA_INHERIT_CLAUDE");
  assert.match(clause, /other than default/);
  assert.match(clause, /Anthropic credentials/);
  assert.ok(!/\bOnly CuliBox's own/.test(base + clause), "no claim that only CuliBox's variables are left out");
  assert.ok(!/Claude login/.test(base), "the base sentence says nothing about a Claude login");
  assert.deepStrictEqual(Array.from(t.box.pfaBaseLine("inherit", "claude")), [base + clause]);
  assert.deepStrictEqual(Array.from(t.box.pfaBaseLine("inherit", "/usr/local/bin/claude")), [base + clause]);
  assert.deepStrictEqual(Array.from(t.box.pfaBaseLine("inherit", "bash")), [base]);
  assert.deepStrictEqual(Array.from(t.box.pfaBaseLine("inherit", "")), [base]);
  assert.deepStrictEqual(Array.from(t.box.pfaBaseLine("clean", "claude")), [t.run("PFA_BASE_LINES").clean], "only inherit carries it");
  // Drawn: a bash profile's form says the base sentence alone; a claude one adds the clause; and it follows the Agent block's pending command.
  const b = page();
  await openAdv(b, "aws-ops", { bin: "bash" });
  assert.deepStrictEqual(hintsOf(field(b, "base").parent), [base]);
  const c = page();
  await openAdv(c, "aws-ops");
  assert.deepStrictEqual(hintsOf(field(c, "base").parent), [base + clause]);
});

// --- Agent block: Permission mode and the box-only critical-rm option (#342) -------------------------------------------

const PM_DEFS = OPTION_DEFS.concat([
  { key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"], flag: "--permission-mode", bins: ["claude"] },
  { key: "skip_critical_rm_prompt", label: "Skip the critical-rm prompt", type: "bool", tier: "box", bins: ["claude"] },
  { key: "skip_permissions_legacy", label: "Skip permissions", type: "bool", flag: "--dangerously-skip-permissions", bins: ["claude"] },
]);
const PM_UNSET = "Not set: CuliBox starts Claude Code in Manual, which asks before edits and commands.";
const PM_UNSET_AGENT = "Claude Code's default. On current versions that is Auto.";
const PM_CLONE = "The agent works on its own copy of the repo.";
const PM_INPLACE = "Your own folder is mounted live. With this on, the agent can delete it, and everything in it, without asking.";
const agentHints = (t) => texts(blockOf(t, "more"), "pfv-hint").join(" ");
const modeSeg = (t) => field(t, "options.permission_mode");
const pickPerm = (t, v) => modeSeg(t).children.find((b) => b.dataset.segvalue === v).click();
const critRm = (t) => field(t, "options.skip_critical_rm_prompt");
const pmPage = async (doc, over) => {
  const t = page(Object.assign({ optionDefs: PM_DEFS }, over));
  if (doc) t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], doc);
  await t.box.pfvShow("aws-ops");
  edit(t, "more");
  return t;
};

test("Agent: Permission mode shows the five labels and the unset line", async () => {
  const t = await pmPage({ options: { model: "claude-opus-5-5", effort: "high" } });
  assert.deepStrictEqual(modeSeg(t).children.map((b) => b.textContent), ["Manual", "Accept edits", "Auto", "Plan", "Bypass"]);
  assert.strictEqual(modeSeg(t).dataset.value, "", "nothing lit");
  assert.ok(agentHints(t).includes(PM_UNSET));
  pickPerm(t, "plan");
  assert.ok(agentHints(t).includes("Reads and plans only. Changes nothing until you approve the plan."));
  assert.ok(!agentHints(t).includes(PM_UNSET));
  // Model, effort, then the two new ones.
  const labels = texts(blockOf(t, "more"), "pfv-flabel");
  assert.deepStrictEqual(labels.filter((l) => ["Model", "Effort", "Permission mode"].includes(l)), ["Model", "Effort", "Permission mode"]);
});

test("Agent: a legacy profile reads as Bypass and picking Plan clears the older form", async () => {
  const t = await pmPage({ options: { model: "claude-opus-5-5", skip_permissions_legacy: true } });
  assert.strictEqual(modeSeg(t).dataset.value, "bypassPermissions");
  assert.ok(agentHints(t).includes("Set by Skip permissions (older form)"));
  assert.ok(agentHints(t).includes("Runs every action without asking."));
  assert.ok(!critRm(t).parent.className.includes("pfv-off"), "the legacy bool is Bypass, so critical-rm is on offer");
  pickPerm(t, "plan");
  assert.ok(!agentHints(t).includes("Set by Skip permissions"));
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { model: "claude-opus-5-5", permission_mode: "plan", skip_permissions_legacy: false });
  // The key stays set, so Advanced (opened on its own) still does not draw it.
  const a = page({ optionDefs: PM_DEFS });
  await openAdv(a, "aws-ops", t.box.docs["aws-ops"]);
  assert.strictEqual(field(a, "options.skip_permissions_legacy"), undefined, "the enum owns it: not drawn in Advanced");
});

test("Agent: a legacy bool stored false is not Bypass, shows the unset line, and still leaves Advanced", async () => {
  const t = await pmPage({ options: { skip_permissions_legacy: false } });
  assert.strictEqual(modeSeg(t).dataset.value, "");
  assert.ok(agentHints(t).includes(PM_UNSET));
  assert.ok(!agentHints(t).includes("Set by"));
  assert.ok(critRm(t).parent.className.includes("pfv-off"), "critical-rm stays dimmed");
  const a = page({ optionDefs: PM_DEFS });
  await openAdv(a, "aws-ops", { options: { skip_permissions_legacy: false } });
  assert.strictEqual(field(a, "options.skip_permissions_legacy"), undefined, "any value of the legacy key is the enum's now");
  // An untouched save keeps the stored false and writes nothing new.
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { skip_permissions_legacy: false });
});

test("Agent: the legacy checkbox stays in Advanced when no Permission mode def applies", async () => {
  const defs = OPTION_DEFS.concat([{ key: "skip_permissions_legacy", label: "Skip permissions", type: "bool", flag: "--dangerously-skip-permissions", bins: ["claude"] }]);
  const t = page({ optionDefs: defs });
  await openAdv(t, "aws-ops", { options: { skip_permissions_legacy: true } });
  assert.ok(field(t, "options.skip_permissions_legacy"), "no enum to own it");
});

// A permission_mode def that cannot say Bypass does not own the older bool: Advanced draws its checkbox as before #342, the Agent
// block says nothing about it, and a ticked one is still Bypass for the critical-rm option (the server counts the flag).
const NOBYPASS_DEFS = PM_DEFS.map((d) => (d.key === "permission_mode" ? Object.assign({}, d, { choices: ["manual", "acceptEdits", "plan"] }) : d));

test("Agent: a permission_mode def without Bypass leaves the legacy checkbox in Advanced and it still enables critical-rm", async () => {
  const doc = { options: { skip_permissions_legacy: true } };
  const a = page({ optionDefs: NOBYPASS_DEFS });
  await openAdv(a, "aws-ops", doc);
  const box = field(a, "options.skip_permissions_legacy");
  assert.ok(box, "the legacy checkbox is drawn in Advanced");
  assert.strictEqual(box.checked, true, "ticked");
  const t = await pmPage(doc, { optionDefs: NOBYPASS_DEFS });
  assert.strictEqual(modeSeg(t).dataset.value, "", "the seg does not read the bool as a mode");
  assert.ok(!critRm(t).parent.className.includes("pfv-off"), "the ticked bool is Bypass, so critical-rm is on offer");
  // The hint says what the run does: Bypass, set by the older bool, not "Claude Code's default".
  assert.ok(agentHints(t).includes("Runs every action without asking."));
  assert.ok(agentHints(t).includes("Set by Skip permissions (older form)"));
  assert.ok(!agentHints(t).includes(PM_UNSET));
  // Not ticked: critical-rm is dimmed, and the unset line stays.
  const off = await pmPage({ options: { skip_permissions_legacy: false } }, { optionDefs: NOBYPASS_DEFS });
  assert.ok(critRm(off).parent.className.includes("pfv-off"));
  assert.ok(agentHints(off).includes(PM_UNSET));
  assert.ok(!agentHints(off).includes("Set by"));
  // A set mode supersedes the bool: its own line, no older-form line.
  const planned = await pmPage({ options: { skip_permissions_legacy: true, permission_mode: "plan" } }, { optionDefs: NOBYPASS_DEFS });
  assert.ok(agentHints(planned).includes("Reads and plans only."));
  assert.ok(!agentHints(planned).includes("Set by"));
  // An untouched save leaves the bool where it was.
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { skip_permissions_legacy: true });
});

test("Agent: critical-rm is dimmed until Bypass, then shows the clone line and the in-place warnbox", async () => {
  const t = await pmPage({ options: { permission_mode: "plan" } });
  const consq = () => texts(blockOf(t, "more"), "pfv-consq").join(" ");
  assert.ok(critRm(t).parent.className.includes("pfv-off"));
  assert.strictEqual(critRm(t).disabled, true);
  assert.strictEqual(byCls(critRm(t).parent, "pfv-applies").length, 0, "no Applies tag");
  assert.ok(texts(critRm(t).parent, "pfv-check-d").join("").includes("In Bypass, Claude Code still stops before an rm of the working folder"));
  assert.ok(consq().includes("Needs Permission mode: Bypass"));
  assert.strictEqual(byCls(blockOf(t, "more"), "warnbox").length, 0);
  pickPerm(t, "bypassPermissions");
  assert.ok(!critRm(t).parent.className.includes("pfv-off"));
  assert.ok(!critRm(t).disabled);
  assert.ok(consq().includes(PM_CLONE));
  assert.ok(!consq().includes("Needs Permission mode"));
  assert.deepStrictEqual(texts(blockOf(t, "more"), "warnbox"), [PM_INPLACE]);
  pickPerm(t, "auto");
  assert.ok(critRm(t).parent.className.includes("pfv-off"));
  assert.strictEqual(byCls(blockOf(t, "more"), "warnbox").length, 0);
});

test("Agent: critical-rm is saved with Bypass, false is not invented, and leaving Bypass sends it off", async () => {
  const t = await pmPage({ options: { permission_mode: "bypassPermissions" } });
  assert.strictEqual(critRm(t).checked, false);
  advTick(t, "options.skip_critical_rm_prompt", true);
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { permission_mode: "bypassPermissions", skip_critical_rm_prompt: true });
  // Never stored, never ticked: the key is not written.
  const n = await pmPage({ options: { permission_mode: "bypassPermissions" } });
  pickPerm(n, "plan");
  assert.strictEqual(await clickBtn(blockOf(n, "more"), "Save"), true);
  assert.deepStrictEqual(n.box.puts[0].options, { permission_mode: "plan" });
  // Stored on, then Plan: the dimmed box is drawn off and is sent off (the server refuses "on" without Bypass).
  const o = await pmPage({ options: { permission_mode: "bypassPermissions", skip_critical_rm_prompt: true } });
  assert.strictEqual(critRm(o).checked, true);
  pickPerm(o, "plan");
  assert.strictEqual(critRm(o).checked, false);
  assert.strictEqual(await clickBtn(blockOf(o, "more"), "Save"), true);
  assert.deepStrictEqual(o.box.puts[0].options, { permission_mode: "plan", skip_critical_rm_prompt: false });
});

test("Agent: the profile's own arguments that turn Bypass on say so and keep critical-rm on offer", async () => {
  const withArgs = PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { bypass_args: true }) : p));
  const t = await pmPage({ options: { permission_mode: "plan" } }, { profiles: withArgs });
  assert.ok(agentHints(t).includes("This project's own arguments also turn Bypass on."));
  assert.ok(!critRm(t).parent.className.includes("pfv-off"));
  const plain = await pmPage({ options: { permission_mode: "plan" } });
  assert.ok(!agentHints(plain).includes("own arguments"));
});

// #472 review: with no mode set, a profile whose own args turn Bypass on runs in Bypass (CuliBox adds no Manual), and one whose
// args pick another mode runs in that: neither may read as the unset Manual.
test("Agent: an unset mode the profile's own arguments decide does not read as Manual", async () => {
  const withArgs = (f) => PROFILES.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, f) : p));
  const b = await pmPage({ options: {} }, { profiles: withArgs({ bypass_args: true, mode_args: true }) });
  assert.ok(!agentHints(b).includes(PM_UNSET));
  assert.ok(agentHints(b).includes("Runs every action without asking."));
  assert.ok(agentHints(b).includes("This project's own arguments also turn Bypass on."));
  const m = await pmPage({ options: {} }, { profiles: withArgs({ mode_args: true }) });
  assert.ok(!agentHints(m).includes(PM_UNSET));
  assert.ok(agentHints(m).includes("This project's own arguments set the mode."));
});

test("Agent: a config.json choice outside the five shows as it is, with no line of its own", async () => {
  const defs = PM_DEFS.map((d) => (d.key === "permission_mode" ? Object.assign({}, d, { choices: ["default", "plan", "bypassPermissions"] }) : d));
  const t = await pmPage({ options: { permission_mode: "default" } }, { optionDefs: defs });
  assert.deepStrictEqual(modeSeg(t).children.map((b) => b.textContent), ["default", "Plan", "Bypass"]);
  assert.strictEqual(modeSeg(t).dataset.value, "default");
  assert.ok(!agentHints(t).includes(PM_UNSET));
});

// #472: unset starts in Manual only where the def can pass it. A config.json def with no manual choice leaves Claude Code's own
// default, and the line says so; with more than six choices the select's empty entry says the same.
test("Agent: the unset line follows whether the def offers Manual", async () => {
  const noManual = PM_DEFS.map((d) => (d.key === "permission_mode" ? Object.assign({}, d, { choices: ["plan", "auto"] }) : d));
  const t = await pmPage({ options: {} }, { optionDefs: noManual });
  assert.ok(agentHints(t).includes(PM_UNSET_AGENT));
  assert.ok(!agentHints(t).includes(PM_UNSET));
  const seven = ["manual", "acceptEdits", "auto", "plan", "bypassPermissions", "dontAsk", "x1"];
  const many = PM_DEFS.map((d) => (d.key === "permission_mode" ? Object.assign({}, d, { choices: seven }) : d));
  const m = await pmPage({ options: {} }, { optionDefs: many });
  assert.strictEqual(modeSeg(m).children[0].textContent, "not set: Manual");
  assert.ok(agentHints(m).includes(PM_UNSET));
  const manyNoManual = PM_DEFS.map((d) => (d.key === "permission_mode" ? Object.assign({}, d, { choices: seven.slice(1).concat(["x2"]) }) : d));
  const n = await pmPage({ options: {} }, { optionDefs: manyNoManual });
  assert.strictEqual(modeSeg(n).children[0].textContent, "not set: Claude Code's default");
  assert.ok(agentHints(n).includes(PM_UNSET_AGENT));
});

test("Agent: a profile with no legacy bool writes no legacy key when a mode is picked", async () => {
  const t = await pmPage({ options: { model: "claude-opus-5-5" } });
  pickPerm(t, "acceptEdits");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { model: "claude-opus-5-5", permission_mode: "acceptEdits" });
});

test("Agent: neither new option is offered for another command", async () => {
  const t = await pmPage({ options: { permission_mode: "plan" } });
  const bin = field(t, "bin");
  bin.value = "bash";
  bin.onchange();
  assert.strictEqual(modeSeg(t), undefined);
  assert.strictEqual(critRm(t), undefined);
});

test("Agent: a server refusal on options.skip_critical_rm_prompt lands in the Agent block", async () => {
  assert.strictEqual(require("../static/profileedit.js").pfvBlockForField("options.skip_critical_rm_prompt"), "more");
  assert.strictEqual(require("../static/profileedit.js").pfvBlockForField("options.permission_mode"), "more");
  assert.strictEqual(require("../static/profileedit.js").pfvBlockForField("options.skip_permissions"), "more");
  const t = await pmPage({ options: { permission_mode: "bypassPermissions" } });
  advTick(t, "options.skip_critical_rm_prompt", true);
  t.box.putFail = apiErr(400, { error: 'profile "aws-ops": options.skip_critical_rm_prompt: "Skip the critical-rm prompt" runs only in a box', field: "options.skip_critical_rm_prompt" });
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), false);
  assert.deepStrictEqual(texts(blockOf(t, "more"), "pfv-ferr").map((x) => x.replace(/^options\.skip_critical_rm_prompt: /, "")), ['"Skip the critical-rm prompt" runs only in a box']);
});

test("Agent: a profile that has not stored the older bypass bool still gets no legacy checkbox beside the Permission mode control", async () => {
  const t = page({ optionDefs: PM_DEFS });
  await openAdv(t, "infra-terraform");
  assert.strictEqual(field(t, "options.skip_permissions_legacy"), undefined, "declared, never stored: still the enum's");
  assert.ok(field(t, "options.permission_mode") && !advSec(t).contains(field(t, "options.permission_mode")), "the Agent part's, not Advanced's");
  assert.ok(field(t, "options.skip_critical_rm_prompt") && !advSec(t).contains(field(t, "options.skip_critical_rm_prompt")));
  // Under bash neither def applies, so nothing is owned and nothing is drawn (Claude-only options).
  const defs = PM_DEFS.map((d) => (d.key === "skip_permissions_legacy" ? { ...d, bins: [] } : d));
  const u = page({ optionDefs: defs });
  await openAdv(u, "infra-terraform");
  assert.strictEqual(field(u, "options.skip_permissions_legacy"), undefined);
});

test("Agent: the read view puts Permission mode and the critical-rm option in the Agent block, not in Advanced", async () => {
  const t = page({ optionDefs: PM_DEFS });
  t.box.docs["aws-ops"] = Object.assign({}, DOCS["aws-ops"], { options: { model: "claude-opus-5-5", skip_permissions_legacy: true, skip_critical_rm_prompt: true } });
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "more"), "Show");
  const rows = byCls(blockOf(t, "more"), "pfv-arow").map((r) => [texts(r, "pfv-ak")[0], r]);
  const perm = rows.find(([k]) => k === "Permissions")[1];
  assert.strictEqual(texts(perm, "pfv-aval")[0].startsWith("Bypass"), true, texts(perm, "pfv-aval")[0]);
  assert.ok(texts(perm, "pfv-asub").join(" ").includes("Set by Skip permissions (older form)"));
  assert.ok(rows.some(([k, r]) => /critical|rm/i.test(k) && texts(r, "pfv-aval")[0] === "on"), "the critical-rm option, on");
  assert.strictEqual(byCls(blockOf(t, "more"), "pfv-applies").length, 0);
  assert.ok(!rows.some(([k]) => k === "Skip permissions"), "the older bool is not an Advanced row");
});

test("Agent: a profile with only the older bypass bool on keeps it, and gains no permission_mode, when something else is saved", async () => {
  const t = await pmPage({ options: { model: "claude-opus-5-5", skip_permissions_legacy: true } });
  pickModel(t, "claude-sonnet-5");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.deepStrictEqual(t.box.puts[0].options, { model: "claude-sonnet-5", skip_permissions_legacy: true });
});

// #168 G1 1-6: the kind column of a Cloud and tokens / Also reachable row draws the glyph of the row's declared kindId, never of its words.
const kindIc = (row) => byCls(row, "pfv-k")[0].children.filter((c) => c instanceof Node && c.tag === "svg");
const kindIcons = (rows) => rows.map((r) => [texts(r, "pfv-k")[0], kindIc(r).map((s) => s.getAttribute("data-icon"))]);

test("the Access block in edit: the kind column of each row draws its declared kind's glyph, 14px", async () => {
  const t = cloudPage({ profiles: [PROFILES[0], cloudView({ clone_share: ["CLAUDE.md"] }), PROFILES[2], PROFILES[3]] });
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  assert.deepStrictEqual(kindIcons(rowsOf(t, "access")), [
    ["AWS", ["cloud"]], ["AWS", ["cloud"]], ["GitHub", ["si:github"]], ["Token", ["key-round"]], ["Token", ["key-round"]],
    ["Folder", ["folder"]], ["Website", ["globe"]], ["Website", ["globe"]],
  ]);
  for (const r of rowsOf(t, "access")) {
    const k = byCls(r, "pfv-k")[0], ic = kindIc(r)[0];
    assert.strictEqual(ic.getAttribute("width"), "14");
    assert.strictEqual(k.children[0], ic, "the glyph comes before the word");
    assert.ok(classesOf(k).includes("has-ic"), "the column says it holds a glyph");
  }
});

test("pfvDrawRow: the glyph follows kindId alone; Old-style AWS still draws the word AWS", () => {
  const t = page();
  const row = (kind, kindId, over) => t.box.pfvDrawRow(Object.assign({ kind, kindId, name: "n", sub: "", scope: "", tag: "", missing: false }, over), []);
  const ic = (r) => kindIc(r).map((s) => s.getAttribute("data-icon"));
  assert.deepStrictEqual(ic(row("Old-style AWS", "aws_legacy")), ["cloud"]);
  assert.strictEqual(texts(row("Old-style AWS", "aws_legacy"), "pfv-k")[0], "AWS");
  // Renaming the word moves nothing; the id decides.
  assert.deepStrictEqual(ic(row("Something else", "token")), ["key-round"]);
  assert.strictEqual(texts(row("Something else", "token"), "pfv-k")[0], "Something else");
  assert.deepStrictEqual(ic(row("Token", "domain")), ["globe"], "the word Token with kindId domain draws the domain glyph");
  // The old shape (no kindId) and a kindId the map does not know draw none, whatever the word says.
  for (const id of [undefined, "", "nope", "constructor", "__proto__", "toString", "hasOwnProperty"]) {
    const r = row("GitHub", id);
    assert.deepStrictEqual(ic(r), [], String(id));
    assert.ok(!classesOf(byCls(r, "pfv-k")[0]).includes("has-ic"), String(id));
    assert.strictEqual(texts(r, "pfv-k")[0], "GitHub");
  }
});

// --- #370: the merge switch under "Bring work home automatically" -------------------------------------------

// The warning dialog is copydialog.js's: the page stands in for it and records what it was asked.
function mergeAsk(t, answer) {
  t.box.mergeAsked = [];
  t.box.mergeAnswer = answer;
  t.run("cdAskMergeHome = async (repo) => { mergeAsked.push(repo); return mergeAnswer; };");
}
const tickAsync = async (t, key, on) => { const cb = field(t, key); cb.checked = on; await cb.onchange(); };

test("merge switch: checking it asks first with the folder to copy; Turn on sends clone_merge_home and the ack, once", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", true);
  assert.deepStrictEqual(t.box.mergeAsked, ["/home/you/work/payments-api"]);
  assert.strictEqual(field(t, "merge-home").checked, true);
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].clone_merge_home, true);
  assert.strictEqual(t.box.puts[0].ack_merge_home, true);
});

test("merge switch: Cancel unchecks it and nothing about it is sent", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  mergeAsk(t, false);
  await tickAsync(t, "merge-home", true);
  assert.strictEqual(field(t, "merge-home").checked, false);
  typeInto(field(t, "share"), "CLAUDE.md");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual("clone_merge_home" in t.box.puts[0], false);
  assert.strictEqual("ack_merge_home" in t.box.puts[0], false);
});

test("merge switch: turning automatic return off unchecks and disables it, and the save sends the opt-out only", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", true);
  tick(t, "auto-return", false);
  assert.strictEqual(field(t, "merge-home").checked, false);
  assert.strictEqual(field(t, "merge-home").disabled, true);
  // Back on: enabled again, but off until the user asks for it (and is warned) again.
  tick(t, "auto-return", true);
  assert.strictEqual(field(t, "merge-home").disabled, false);
  assert.strictEqual(field(t, "merge-home").checked, false);
  tick(t, "auto-return", false);
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].clone_no_auto_return, true);
  assert.strictEqual("clone_merge_home" in t.box.puts[0], false);
  assert.strictEqual("ack_merge_home" in t.box.puts[0], false);
});

test("merge switch: an unchecked box is no change; a stored switch is kept when the Folder block changes the folder, and the ack is the server's to ask", async () => {
  const t = clonePage();
  t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { clone_no_auto_return: undefined, clone_merge_home: true });
  await openCopy(t, "gitops-clone");
  assert.strictEqual(field(t, "merge-home").checked, true, "the stored switch");
  assert.ok(byCls(t.els["pfv-in"], "pfv-unsaved")[0].hidden, "opened and not touched is no change");
  clickBtn(blockOf(t, "more"), "Cancel");
  edit(t, "folder");
  lastPicker(t).pick("/home/you/work/other");
  await clickBtn(blockOf(t, "folder"), "Save");
  const body = t.box.puts[0];
  assert.strictEqual(body.clone_of, "/home/you/work/other");
  assert.strictEqual(body.clone_merge_home, true, "kept");
  assert.strictEqual("ack_merge_home" in body, false, "no ack from the form: the server asks for it (400 merge_home_ack, routed to More settings: the next test)");
});

// --- #370 fix round 1: the ack names the repo the dialog showed ---------------------------------------------

// The server's refusal when a save changes clone_of while the switch is on (profilerev.go writeSaveErr).
const mergeAck400 = (repo) => apiErr(400, { error: 'profile "gitops-clone": clone_merge_home lets this profile\'s box change the branch you have checked out in ' + repo + " on this machine (only by fast-forward, never over uncommitted work). Save again and confirm to turn it on", code: "merge_home_ack", field: "clone_merge_home" });

test("merge switch: after the server asks for the ack (the Folder block changed the repo), the dialog names the repo the save sends, and the save carries its ack", async () => {
  const t = clonePage();
  t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { clone_no_auto_return: undefined, clone_merge_home: true });
  await t.box.pfvShow("gitops-clone");
  edit(t, "folder");
  lastPicker(t).pick("/home/you/work/other");
  t.box.putFail = mergeAck400("/home/you/work/other");
  await clickBtn(blockOf(t, "folder"), "Save");
  assert.ok(field(t, "merge-home"), "the refusal opens More settings on its switch");
  assert.strictEqual(texts(blockOf(t, "more"), "pfv-ferr").length, 1, "with the server's words under it");
  t.box.putFail = null;
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", false);
  await tickAsync(t, "merge-home", true);
  assert.deepStrictEqual(t.box.mergeAsked, ["/home/you/work/other"], "the Folder block's pending repo, not the stored /home/you/work/k8s-gitops");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  const body = t.box.puts[t.box.puts.length - 1];
  assert.deepStrictEqual([body.clone_of, body.clone_merge_home, body.ack_merge_home], ["/home/you/work/other", true, true]);
});

test("merge switch: an ack given for the stored repo is not sent when the Folder block changes the repo in the same save", async () => {
  const t = clonePage();
  t.box.docs["gitops-clone"] = Object.assign({}, CLONE_DOC, { clone_no_auto_return: undefined });
  await openCopy(t, "gitops-clone");
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", true);
  assert.deepStrictEqual(t.box.mergeAsked, ["/home/you/work/k8s-gitops"]);
  // Two blocks are open at once only through a repair: the save is refused about the folder, which opens the Folder block.
  t.box.putFail = apiErr(400, { error: 'profile "gitops-clone": clone_of is wrong', field: "clone_of" });
  await clickBtn(blockOf(t, "more"), "Save");
  assert.ok(blockOf(t, "folder") && field(t, "folder"), "the Folder block is open as a repair");
  t.box.putFail = null;
  lastPicker(t).pick("/home/you/work/other");
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save"), true);
  assert.strictEqual(t.box.puts.length, 2);
  const body = t.box.puts[1];
  assert.deepStrictEqual([body.clone_of, body.clone_merge_home], ["/home/you/work/other", true], "one save carries both blocks");
  assert.strictEqual("ack_merge_home" in body, false, "the dialog named /home/you/work/k8s-gitops, not /home/you/work/other");
});

test("merge switch: a round trip through Work in this folder keeps the ack for the same folder", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", true);
  pickMode(t, "folder");
  pickMode(t, "copy");
  assert.strictEqual(await clickBtn(blockOf(t, "more"), "Save"), true);
  assert.strictEqual(t.box.puts[0].ack_merge_home, true);
  assert.strictEqual(t.box.puts[0].clone_merge_home, true);
});

test("merge switch: with no folder the dialog is not opened and the box stays unchecked", async () => {
  const t = page();
  await openCopy(t, "infra-terraform");
  pickMode(t, "copy");
  mergeAsk(t, true);
  await tickAsync(t, "merge-home", true);
  assert.deepStrictEqual(t.box.mergeAsked, []);
  assert.strictEqual(field(t, "merge-home").checked, false);
});

test("merge switch: while disabled the label is dimmed too (pfv-off), and the reason shows as its title", async () => {
  const t = page();
  await openCopy(t);
  pickMode(t, "copy");
  const lab = () => field(t, "merge-home").parent;
  assert.strictEqual(lab().classList.contains("pfv-off"), false);
  tick(t, "auto-return", false);
  assert.strictEqual(lab().classList.contains("pfv-off"), true);
  assert.strictEqual(lab().title, "Merging needs automatic return");
  tick(t, "auto-return", true);
  assert.strictEqual(lab().classList.contains("pfv-off"), false);
  assert.strictEqual(lab().title, "");
});

test("pfvInputs passes the page's next step to the read view", () => {
  const src = fs.readFileSync(path.join(STATIC, "profilepage.js"), "utf8");
  assert.match(src, /function pfvInputs\(\)[\s\S]*?boxNextStep: typeof boxNextStep === "string" \? boxNextStep : ""/);
});

// --- #414 D9: the first credential asks which recent websites to keep (keephosts.js) --------------------------------------------

const KEEP_REPLY = { hosts: [{ host: "pypi.org", count: 520, last: "2026-12-04T10:00:00Z" }, { host: "files.pythonhosted.org", count: 311, last: "2026-12-04T10:00:00Z" }], history: true, truncated: false };
const KEEP_NO_HISTORY = { hosts: [], history: false, truncated: false };
const settleN = async (n) => { for (let i = 0; i < (n || 6); i++) await settle(); };
// infra-terraform binds nothing: adding its first connection is the edit that cuts the network.
async function keepFirst(over, doc) {
  const t = pickPage(Object.assign({ keepReply: KEEP_REPLY }, over));
  if (doc) t.box.docs["infra-terraform"] = Object.assign({}, DOCS["infra-terraform"], doc);
  await t.box.pfvShow("infra-terraform");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN();
  return t;
}
const keepPanelOf = (t) => byCls(blockOf(t, "access"), "keep-panel")[0];
const cloudBtns = (t) => byCls(blockOf(t, "access"), "btn").filter((b) => !b.hidden).map((b) => b.textContent);
const keepClick = async (t, label) => { byText(blockOf(t, "access"), "button", label)[0].click(); await settleN(); };

test("D9 desktop: the first AWS connection asks the keep-hosts route once, with the draft, and the panel replaces the block's Save", async () => {
  const t = await keepFirst();
  assert.strictEqual(t.box.keepPosts.length, 1);
  assert.strictEqual(t.box.keepPosts[0].path, "/api/profiles/infra-terraform/keep-hosts");
  assert.deepStrictEqual(t.box.keepPosts[0].body.aws_connections, ["sandbox"]);
  const panel = keepPanelOf(t);
  assert.ok(panel, "the panel is drawn");
  assert.strictEqual(panel.parent.className, "pfv-keep", "in the block's keep slot, under the rows");
  assert.ok(hasCls("pfv-edit-body")(panel.parent.parent) && panel.parent.parent.parent === blockOf(t, "access"), "inside the open block's body");
  assert.deepStrictEqual(texts(panel, "keep-host"), ["pypi.org", "files.pythonhosted.org"]);
  assert.deepStrictEqual(texts(panel, "keep-count"), ["520", "311"]);
  assert.deepStrictEqual(cloudBtns(t).filter((b) => /^Save/.test(b)), ["Save with 2 websites", "Save without them"], "the block's own Save is gone");
  assert.strictEqual(t.box.puts.length, 0, "nothing saved yet");
});

test("D9 desktop: 'Save with 2 websites' is one PUT carrying both hosts in egress_allow", async () => {
  const t = await keepFirst();
  await keepClick(t, "Save with 2 websites");
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["pypi.org", "files.pythonhosted.org"]);
  assert.strictEqual(t.box.puts[0].egress_open, undefined);
  assert.strictEqual(t.box.keepPosts.length, 1, "no second ask");
  assert.strictEqual(keepPanelOf(t), undefined, "the block closed after the save");
});

test("D9 desktop: unticking one host sends only the ticked one; unticking all is 'without' and sends no egress_allow", async () => {
  const t = await keepFirst();
  const boxes = () => byCls(keepPanelOf(t), "check-box");
  boxes()[1].checked = false; boxes()[1].onchange();
  assert.deepStrictEqual(cloudBtns(t).filter((b) => /^Save/.test(b)), ["Save with 1 website", "Save without them"]);
  boxes()[0].checked = false; boxes()[0].onchange();
  assert.deepStrictEqual(cloudBtns(t).filter((b) => /^Save/.test(b)), ["Save without them"]);
  boxes()[0].checked = true; boxes()[0].onchange();
  await keepClick(t, "Save with 1 website");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["pypi.org"]);
});

test("D9 desktop: 'Save without them' saves the binding with no new website", async () => {
  const t = await keepFirst();
  await keepClick(t, "Save without them");
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
});

test("D9 desktop: the merge adds to what the project already lists, once each", async () => {
  const t = await keepFirst({}, { egress_allow: ["pypi.org", "api.example.com"] });
  await keepClick(t, "Save with 2 websites");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["pypi.org", "api.example.com", "files.pythonhosted.org"]);
});

test("D9 desktop: a shared file host starts unticked and carries its line", async () => {
  const reply = { hosts: [{ host: "pypi.org", count: 5 }, { host: "storage.googleapis.com", count: 3 }], history: true };
  const t = await keepFirst({ keepReply: reply });
  const rows = byCls(keepPanelOf(t), "keep-row");
  assert.deepStrictEqual(rows.map((r) => byCls(r, "check-box")[0].checked), [true, false]);
  assert.deepStrictEqual(texts(keepPanelOf(t), "keep-shared"), ["This host stores files for anyone: allowing it lets the agent upload data there."]);
  await keepClick(t, "Save with 1 website");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["pypi.org"]);
});

test("D9 desktop: removing the binding again hides the panel and brings the block's Save back; adding it again asks nothing new", async () => {
  const t = await keepFirst();
  byText(rowFor(t, "access", "AWS", "sandbox"), "button", "Remove")[0].click();
  await settleN();
  assert.strictEqual(keepPanelOf(t), undefined);
  assert.ok(cloudBtns(t).includes("Save"));
  assert.ok(!cloudBtns(t).some((b) => /Save with/.test(b)));
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN();
  assert.ok(keepPanelOf(t), "the panel is back");
  assert.strictEqual(t.box.keepPosts.length, 1, "the answer of the first ask is reused until the block closes");
});

test("D9 desktop: an edit that adds no binding, or one that only adds to a bound project, never asks", async () => {
  const t = pickPage({ keepReply: KEEP_REPLY });
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN();
  assert.strictEqual(t.box.keepPosts.length, 0, "aws-ops already holds credentials");
  assert.strictEqual(keepPanelOf(t), undefined);
  const u = pickPage({ keepReply: KEEP_REPLY });
  await u.box.pfvShow("infra-terraform");
  edit(u, "access");
  await settleN();
  assert.strictEqual(u.box.keepPosts.length, 0, "editing the websites binds nothing");
});

test("D9 desktop: an egress_open project never sees the panel (its network is not cut) and saves normally", async () => {
  const t = await keepFirst({}, { egress_open: true });
  assert.strictEqual(t.box.keepPosts.length, 0, "not even asked");
  assert.strictEqual(keepPanelOf(t), undefined);
  assert.ok(cloudBtns(t).includes("Save"));
  await keepClick(t, "Save");
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
});

test("D9 desktop: no box history says so in the panel and the block's own Save stays", async () => {
  const t = await keepFirst({ keepReply: KEEP_NO_HISTORY });
  const panel = keepPanelOf(t);
  assert.ok(panel);
  assert.strictEqual(texts(panel, "keep-body")[0], "This project has not run in a box yet, so there is nothing to keep. A website its box is refused later shows on the session's Access tab with Allow.");
  assert.strictEqual(byCls(panel, "btn").length, 0);
  assert.ok(cloudBtns(t).includes("Save"));
  await keepClick(t, "Save");
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
});

test("D9 desktop: history but nothing to keep draws no panel", async () => {
  const t = await keepFirst({ keepReply: { hosts: [], history: true, truncated: false } });
  assert.strictEqual(keepPanelOf(t), undefined);
  assert.ok(cloudBtns(t).includes("Save"));
  assert.strictEqual(texts(blockOf(t, "access"), "keep-note").length, 0, "and no failure line either");
});

test("D9 desktop: a failed keep-hosts call never blocks the save: no panel, the normal Save, one muted line", async () => {
  const t = await keepFirst({ keepFail: apiErr(500, { error: "could not read the egress audit" }) });
  assert.strictEqual(keepPanelOf(t), undefined);
  assert.deepStrictEqual(texts(blockOf(t, "access"), "keep-note"), ["Could not check which websites this project's box reached, so this saves without keeping any."]);
  assert.ok(cloudBtns(t).includes("Save"));
  await keepClick(t, "Save");
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
  assert.strictEqual(t.box.keepPosts.length, 1);
});

test("D9 desktop: an answer that is not a keep-hosts reply counts as a failure", async () => {
  const t = await keepFirst({ keepReply: null });
  assert.strictEqual(keepPanelOf(t), undefined);
  assert.ok(cloudBtns(t).includes("Save"));
  assert.strictEqual(texts(blockOf(t, "access"), "keep-note").length, 1);
});

test("D9 desktop: while the answer is out Save is off; a late answer for a block that closed is dropped", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const t = pickPage({ keepReply: KEEP_REPLY });
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "POST" && /keep-hosts$/.test(p)) await gate; return real(p, o); };
  await t.box.pfvShow("infra-terraform");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN(2);
  const save = byText(blockOf(t, "access"), "button", "Save")[0];
  assert.strictEqual(save.disabled, true, "Save waits for the answer");
  clickBtn(blockOf(t, "access"), "Discard");
  await settleN(2);
  release();
  await settleN();
  assert.strictEqual(keepPanelOf(t), undefined, "the block closed: a late answer draws nothing");
  assert.strictEqual(t.box.puts.length, 0);
});

test("D9 desktop: another block's Save does not save an unanswered question's binding", async () => {
  const t = await keepFirst();
  // A refused save opens the block it names beside the open one (a repair block): both footers save the same merged profile.
  t.box.pfvOpenRepair("more");
  t.box.pfvRender();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["access", "more"]);
  await saveBlock(t, "more");
  await settleN();
  assert.strictEqual(t.box.puts.length, 0, "nothing is written");
  assert.ok(texts(blockOf(t, "more"), "pfv-top-err")[0].includes('"Keep these websites reachable?" in Access first'), "it says where to answer");
  assert.ok(keepPanelOf(t), "the question is still there");
});

test("D9 desktop: the Access save goes through pfvSaveBlock with the hosts and nothing else changes in the body", async () => {
  const t = await keepFirst();
  await keepClick(t, "Save with 2 websites");
  const body = t.box.puts[0];
  assert.strictEqual(body.name, "infra-terraform");
  assert.strictEqual(body.rev, "r2", "the revision the page loaded");
  assert.ok(body.schema, "and its schema");
});

// Fix round 1: the question is out (network-bound, up to 8 s): no block saves the first credential past it.
async function keepLoading(over) {
  let release;
  const gate = new Promise((r) => { release = r; });
  const t = pickPage(Object.assign({ keepReply: KEEP_REPLY }, over));
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "POST" && /keep-hosts$/.test(p)) await gate; return real(p, o); };
  await t.box.pfvShow("infra-terraform");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN(2);
  return { t, release };
}

test("D9 desktop: while the question is loading, another open block's Save sends no PUT; the answer then decides", async () => {
  const { t, release } = await keepLoading();
  t.box.pfvOpenRepair("more");
  t.box.pfvRender();
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), ["access", "more"]);
  await saveBlock(t, "more");
  await settleN(2);
  assert.strictEqual(t.box.puts.length, 0, "the binding is not carried through unasked");
  assert.ok(texts(blockOf(t, "more"), "pfv-top-err")[0].includes('"Keep these websites reachable?" in Access first'));
  release();
  await settleN();
  assert.ok(keepPanelOf(t), "the question arrives");
  await saveBlock(t, "more");
  await settleN(2);
  assert.strictEqual(t.box.puts.length, 0, "and still holds once it is a list");
  await keepClick(t, "Save without them");
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
});

test("D9 desktop: the block's own Save is refused while loading too", async () => {
  const { t } = await keepLoading();
  await saveBlock(t, "access");
  await settleN(2);
  assert.strictEqual(t.box.puts.length, 0);
});

test("D9 desktop: a keep-hosts call that fails lets another block save again", async () => {
  const { t, release } = await keepLoading({ keepFail: apiErr(500, { error: "down" }) });
  t.box.pfvOpenRepair("more");
  t.box.pfvRender();
  await saveBlock(t, "more");
  await settleN(2);
  assert.strictEqual(t.box.puts.length, 0, "refused while it is out");
  release();
  await settleN();
  assert.strictEqual(keepPanelOf(t), undefined);
  await saveBlock(t, "more");
  await settleN();
  assert.strictEqual(t.box.puts.length, 1, "failed: the normal save");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
});

// --- a Host project keeps its credentials; one that names no tier is still moved to Box in the same save (#414 J2c, changed) ---------
const MOVED_CREDS = "New session now opens on Box, because this project holds credentials. Host is still one click away.";
const MOVED_WEBSITES = "New session now opens on Box, because this project has websites. Host is still one click away.";
const NOTHING_TO_KEEP = { hosts: [], history: true, truncated: false };
// infra-terraform as the page finds it with its list row on Host. hostInfra: the project itself is saved as Host. bareInfra: it names
// no tier (stored ""), and the row reads Host only because the instance's default is host.
function hostRowInfra(over, stored) {
  const t = pickPage(Object.assign({ keepReply: NOTHING_TO_KEEP }, over));
  const creds = {};
  for (const k of ["tokens", "aws_connections"]) if (stored[k]) creds[k] = stored[k];
  t.box.profiles = t.box.profiles.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { runtime: "host" }, creds) : p));
  t.box.docs["infra-terraform"] = stored;
  return t;
}
function hostInfra(over, doc) { return hostRowInfra(over, Object.assign({}, DOCS["infra-terraform"], { runtime: "host" }, doc)); }
function bareInfra(over, doc) {
  const d = Object.assign({}, DOCS["infra-terraform"], doc);
  delete d.runtime;
  return hostRowInfra(over, d);
}
const movedLines = (t) => texts(t.els["pfv-in"], "pfv-warn").filter((s) => /^New session now opens on Box/.test(s));
// Add the connection "sandbox", or the token, and wait for whatever the page asks the server.
const addSandbox = async (t) => {
  await t.box.pfvShow("infra-terraform");
  clickBtn(blockOf(t, "access"), "+ Add access");
  optBtn(t, "access", "sandbox").click();
  await settleN();
};
const addToken = async (t) => {
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "token", name: "grafana-prod" }), true);
  await settleN();
};
const addWebsite = (t, n) => {
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "domain", name: "api.example.com" }), true);
  typeInto(field(t, "domain:" + (n || 0)), "api.example.com");
};

// Review Focus 3: the trap. The page fills the tier in for a project that names none, so on an instance whose default is Host the draft
// says "host" though nobody chose it: its first credential must not stay there unasked.
test("a project that names no tier, on an instance that defaults to Host, given its first token: the PUT says box and the page says why", async () => {
  const t = bareInfra();
  const asked = recordAsks(t, true);
  await addToken(t);
  assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Host", "the page reads it as Host");
  assert.strictEqual(await saveBlock(t, "access"), true, "saved at the first press");
  assert.strictEqual(t.box.puts.length, 1, "one PUT");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod"]);
  assert.deepStrictEqual(movedLines(t), [MOVED_CREDS]);
  assert.strictEqual(asked.length, 0, "nothing was asked, so nothing may stay on Host");
  assert.strictEqual(t.run("pfvState").doc.runtime, "box", "what the page holds now is the saved project");
});

test("the same with a connection and with a GitHub owner: every credential moves a project that names no tier", async () => {
  const t = bareInfra();
  await addSandbox(t);
  assert.strictEqual(await saveBlock(t, "access"), true);
  assert.deepStrictEqual([t.box.puts[0].runtime, t.box.puts[0].aws_connections], ["box", ["sandbox"]]);
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-ferr").concat(texts(t.els["pfv-in"], "pfv-top-err")), [], "no refusal text anywhere");
  assert.deepStrictEqual(movedLines(t), [MOVED_CREDS]);
  const g = bareInfra();
  await g.box.pfvShow("infra-terraform");
  edit(g, "access");
  assert.strictEqual(g.box.pfvAddRow("access", { kind: "github", login: "app:acme-app" }), true);
  typeInto(field(g, "gh:0:owner"), "culiops");
  typeInto(field(g, "gh:0:repos"), "payments-api");
  await settleN();
  assert.strictEqual(await saveBlock(g, "access"), true);
  assert.strictEqual(g.box.puts[0].runtime, "box");
  assert.strictEqual(g.box.puts[0].github.owners[0].owner, "culiops");
  assert.deepStrictEqual(movedLines(g), [MOVED_CREDS]);
});

test("a project saved as Host keeps its first credential on Host: no move, no keep question, no note; the PUT is what was typed", async () => {
  for (const [add, key, want] of [[addSandbox, "aws_connections", ["sandbox"]], [addToken, "tokens", ["grafana-prod"]]]) {
    const t = hostInfra({ keepReply: KEEP_REPLY });
    const asked = recordAsks(t, true);
    await add(t);
    assert.strictEqual(t.box.keepPosts.length, 0, key + ": no list will limit it, so there is nothing to keep");
    assert.strictEqual(keepPanelOf(t), undefined, key);
    assert.strictEqual(await saveBlock(t, "access"), true, key);
    assert.strictEqual(t.box.puts.length, 1);
    assert.strictEqual(t.box.puts[0].runtime, "host", key);
    assert.deepStrictEqual(t.box.puts[0][key], want);
    assert.deepStrictEqual(movedLines(t), [], key);
    assert.strictEqual(asked.length, 0, key + ": saving it as Host was the answer");
  }
});

test("the keep question appears for a project that names no tier: 'Save with 2 websites' is one PUT, with Box, the connection and the websites", async () => {
  const t = bareInfra({ keepReply: KEEP_REPLY });
  await addSandbox(t);
  assert.ok(keepPanelOf(t), "the document that will be sent is a Box one, so its list is about to start");
  assert.strictEqual(t.box.keepPosts[0].body.runtime, "box", "and that document is what the server is asked about");
  await keepClick(t, "Save with 2 websites");
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["pypi.org", "files.pythonhosted.org"]);
  assert.deepStrictEqual(movedLines(t), [MOVED_CREDS], "the websites it brought along are not named as the reason");
});

test("a Host project given a website is moved, also with credentials: the line names websites, and the credentials go along to Box", async () => {
  const t = hostInfra();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  addWebsite(t);
  await settleN();
  await saveBlock(t, "access");
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.com"]);
  assert.deepStrictEqual(movedLines(t), [MOVED_WEBSITES]);
  const c = hostInfra({}, { tokens: ["grafana-prod"] });
  await c.box.pfvShow("infra-terraform");
  edit(c, "access");
  addWebsite(c);
  await settleN();
  await saveBlock(c, "access");
  assert.deepStrictEqual([c.box.puts[0].runtime, c.box.puts[0].tokens, c.box.puts[0].egress_allow], ["box", ["grafana-prod"], ["api.example.com"]]);
  assert.deepStrictEqual(movedLines(c), [MOVED_WEBSITES], "its credentials could stay on Host: the website is why it moved");
});

test("a first credential and a website in one edit of a Host project: it goes to Box, so the keep question does appear", async () => {
  const t = hostInfra({ keepReply: KEEP_REPLY });
  await addSandbox(t);
  assert.strictEqual(t.box.keepPosts.length, 0);
  addWebsite(t);
  await settleN();
  assert.strictEqual(t.box.keepPosts.length, 1);
  assert.ok(keepPanelOf(t));
  await keepClick(t, "Save with 2 websites");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["api.example.com", "pypi.org", "files.pythonhosted.org"]);
  assert.deepStrictEqual(movedLines(t), [MOVED_WEBSITES]);
});

test("a project that is already Box gets no note, and its save is the normal one", async () => {
  const t = pickPage({ keepReply: NOTHING_TO_KEEP });
  await addSandbox(t);
  await saveBlock(t, "access");
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(movedLines(t), []);
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-warn"), []);
});

test("a Host project saved with nothing box-only added stays Host, with no note, and its credentials are sent as they are", async () => {
  for (const doc of [{}, { tokens: ["grafana-prod"] }]) {
    const t = hostInfra({}, doc);
    await t.box.pfvShow("infra-terraform");
    edit(t, "more");
    pickModel(t, "claude-opus-5");
    await saveBlock(t, "more");
    assert.strictEqual(t.box.puts.length, 1);
    assert.strictEqual(t.box.puts[0].runtime, "host");
    assert.deepStrictEqual(t.box.puts[0].tokens, doc.tokens);
    assert.deepStrictEqual(movedLines(t), []);
  }
});

test("the server's warnings still show after the moved line, and a refused save shows no moved line", async () => {
  const t = bareInfra();
  t.box.putReply = { warnings: ["something the server said"] };
  await addSandbox(t);
  await saveBlock(t, "access");
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-warn"), [MOVED_CREDS, "something the server said"]);

  const u = bareInfra();
  u.box.putFail = apiErr(400, { error: 'profile "infra-terraform": aws_connections[0] "sandbox" is not defined in aws_connections', field: "aws_connections[0]" });
  await addSandbox(u);
  await saveBlock(u, "access");
  assert.deepStrictEqual(movedLines(u), [], "nothing was saved, so nothing moved");
});

test("choosing Host for a Box project that holds credentials: the question names them, and they are kept in the PUT", async () => {
  const t = pickPage({ keepReply: NOTHING_TO_KEEP }, { context_paths: undefined, egress_allow: undefined });
  t.box.profiles = t.box.profiles.map((p) => (p.name === "aws-ops" ? Object.assign({}, p, { context_paths: [], egress_allow: [] }) : p));
  let asked = recordAsks(t, false);
  await t.box.pfvShow("aws-ops");
  edit(t, "folder");
  segBtn(t, "host").click();
  assert.strictEqual(await clickBtn(blockOf(t, "folder"), "Save as host…"), false);
  assert.strictEqual(t.box.puts.length, 0, "Cancel saves nothing");
  assert.strictEqual(asked.length, 1);
  assert.ok(asked[0].body.includes("Its credentials (" + CLOUD_CREDS + ") come along as the default, not a limit: any program running as you can get them. "), asked[0].body);
  asked = recordAsks(t, true);
  await clickBtn(blockOf(t, "folder"), "Save as host…");
  assert.strictEqual(asked.length, 1);
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, CLOUD_DOC.aws_connections);
  assert.deepStrictEqual(t.box.puts[0].tokens, CLOUD_DOC.tokens);
  assert.deepStrictEqual(t.box.puts[0].github, CLOUD_DOC.github);
  assert.deepStrictEqual(movedLines(t), []);
});

// A project that names no tier reads as Host on such an instance: its Folder block already shows Host lit, so there is nothing to pick and
// nothing asked. Saving that block must not be the way its credential gets onto Host.
test("no save without the question puts a credential on Host: the Folder block beside a pending first token still sends box", async () => {
  const t = bareInfra();
  const asked = recordAsks(t, true);
  await addToken(t);
  t.box.pfvOpenRepair("folder");
  t.box.pfvRender();
  assert.strictEqual(field(t, "runtime").dataset.value, "host");
  segBtn(t, "host").click();
  lastPicker(t).pick("/home/you/work/other");
  await saveBlock(t, "folder");
  assert.strictEqual(asked.length, 0);
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].runtime, "box");
  assert.deepStrictEqual(t.box.puts[0].tokens, ["grafana-prod"]);
  assert.deepStrictEqual(movedLines(t), [MOVED_CREDS]);
});

test("Host picked beside a pending first credential: no keep question (the project will have no list), the host question names it, and the PUT keeps it", async () => {
  const t = pickPage({ keepReply: KEEP_REPLY });
  await addSandbox(t);
  assert.strictEqual(t.box.keepPosts.length, 1, "on Box it is asked");
  t.box.pfvOpenRepair("folder");
  t.box.pfvRender();
  segBtn(t, "host").click();
  await settleN();
  assert.strictEqual(keepPanelOf(t), undefined, "Host has no list to cut");
  const asked = recordAsks(t, true);
  await clickBtn(blockOf(t, "folder"), "Save as host…");
  await settleN();
  assert.strictEqual(asked.length, 1);
  assert.match(asked[0].body, /Its credentials \(AWS sandbox\) come along/);
  assert.strictEqual(t.box.puts[0].runtime, "host");
  assert.deepStrictEqual(t.box.puts[0].aws_connections, ["sandbox"]);
  assert.strictEqual(t.box.puts[0].egress_allow, undefined);
  assert.deepStrictEqual(movedLines(t), []);
});

// --- Access on a Host project that holds credentials: the line, and Open on Box instead (design H3) -----------------------------------
const HOST_CREDS_LINE = "This project opens on Host. There its credentials are the default, not a limit: any program running as you can get them.";
const OPEN_ON_BOX = "Open on Box instead";
// As the user sees them: in edit they are hidden while the form's save would not leave a credential on Host.
const lineNode = (t) => byCls(t.els["pfv-in"], "pfv-tnote").find((n) => n.textContent === HOST_CREDS_LINE && !n.hidden);
const boxBtn = (t) => byText(t.els["pfv-in"], "button", OPEN_ON_BOX).find((n) => !n.hidden);
const withToken = (over, doc) => hostInfra(over, Object.assign({ tokens: ["grafana-prod"] }, doc));

test("Access of a Host project with a credential says what Host means for it, after the rows, then Open on Box instead", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  const line = lineNode(t);
  assert.ok(line, "the line is there");
  assert.strictEqual(line.parent.parent, blockOf(t, "access"));
  const kids = line.parent.children;
  assert.ok(hasCls("pfv-arows")(kids[0]), "the rows come first");
  assert.strictEqual(kids.indexOf(line), 1);
  assert.strictEqual(kids[2], boxBtn(t));
  assert.strictEqual(kids[3].textContent, "+ Add access");
  assert.ok(!boxBtn(t).disabled);
  assert.strictEqual(t.run("PFC_HOST_CREDS_LINE"), HOST_CREDS_LINE);
});

test("the line and the button are only for Host and a credential: not on Box, not without one, not where Host is not what New session opens on", async () => {
  const cases = [
    ["a Box project with credentials", cloudPage(), "aws-ops"],
    ["a Host project with none", hostInfra(), "infra-terraform"],
    ["a project that names no tier, with none", bareInfra(), "infra-terraform"],
  ];
  // Its Host run would drop a box-only setting, so New session opens it on Box: "opens on Host" would be false.
  const drops = withToken();
  drops.box.profiles = drops.box.profiles.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { host_drops: ["DOCKER_HOST (box only)"] }) : p));
  cases.push(["a Host project New session opens on Box", drops, "infra-terraform"]);
  for (const [what, t, name] of cases) {
    await t.box.pfvShow(name);
    assert.strictEqual(lineNode(t), undefined, what);
    assert.strictEqual(boxBtn(t), undefined, what);
    edit(t, "access");
    assert.strictEqual(lineNode(t), undefined, what + ", in edit");
    assert.strictEqual(boxBtn(t), undefined, what + ", in edit");
  }
});

test("a connection, a GitHub binding or an old-style AWS setting brings the line as a token does", async () => {
  for (const creds of [{ aws_connections: ["sandbox"] }, { github: CLOUD_DOC.github }, { aws: { source_profile: "s", region: "eu-west-1", label: "old-aws" } }]) {
    const t = hostInfra({}, creds);
    await t.box.pfvShow("infra-terraform");
    assert.ok(lineNode(t) && boxBtn(t), JSON.stringify(creds));
  }
});

test("Access in edit has the line and the button after the rows and the website switch, as the read view does; the button is off while any block is open, changed or not, and says so", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  const line = lineNode(t);
  assert.ok(line);
  const kids = line.parent.children;
  assert.ok(kids.indexOf(line) > kids.findIndex(hasCls("pfv-rows")), "after the rows");
  // They come and go with what is typed and ticked above them, so nothing the pointer is on may be under them.
  assert.strictEqual(kids.indexOf(line), kids.findIndex(hasCls("pfv-check")) + 1, "and after the website switch");
  assert.strictEqual(kids[kids.indexOf(line) + 1], boxBtn(t));
  assert.ok(hasCls("pfv-addwrap")(kids[kids.indexOf(line) + 2]), "then + Add access");
  assert.strictEqual(boxBtn(t).disabled, true);
  assert.strictEqual(boxBtn(t).title, "Save or discard the open block first");
  clickBtn(blockOf(t, "access"), "Cancel");
  assert.strictEqual(boxBtn(t).disabled, false, "closed again: on again");
  assert.strictEqual(boxBtn(t).title || "", "");
  // Another block open: the button in the read view is off too, and a click that got through anyway drops nothing.
  edit(t, "more");
  pickModel(t, "claude-opus-5");
  assert.strictEqual(boxBtn(t).disabled, true);
  assert.strictEqual(await t.box.pfcOpenOnBox(boxBtn(t)), false);
  assert.strictEqual(t.box.puts.length, 0);
  assert.strictEqual(t.run("pfvState").pending, true, "the unsaved edit is still there");
});

test("Open on Box instead sends the stored project with runtime box and nothing else changed, then shows what was saved", async () => {
  const t = withToken({}, { default_cwd: "/home/you/work/infra", options: { model: "claude-opus-5-5" }, env: { A: "1" } });
  const asked = recordAsks(t, true);
  await t.box.pfvShow("infra-terraform");
  const stored = JSON.parse(JSON.stringify(t.box.docs["infra-terraform"]));
  t.box.rowFor = (d) => Object.assign({}, PROFILES[2], { name: d.name, runtime: d.runtime, tokens: d.tokens, network: "allowlist" });
  assert.strictEqual(await boxBtn(t).click(), true);
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0], Object.assign({}, stored, { runtime: "box", rev: "r2", schema: "sch-1" }));
  assert.strictEqual(asked.length, 0, "the way to the safer tier asks nothing");
  assert.strictEqual(t.run("pfvState").doc.runtime, "box");
  assert.strictEqual(texts(blockOf(t, "folder"), "pfv-sub")[0], "New session opens on: Box · in place (automatic)");
  assert.strictEqual(lineNode(t), undefined);
  assert.strictEqual(boxBtn(t), undefined);
  assert.deepStrictEqual(movedLines(t), [], "the user asked for Box: no line to explain it");
  assert.ok(byCls(blockOf(t, "access"), "pfv-saved").some((n) => !n.hidden), "Saved, in the block it was pressed in");
  assert.strictEqual(Node.focused, t.run("pfvRefs").edit.access, "the pressed button is gone: focus goes to the block's Edit");
});

test("Open on Box instead, refused: the sentence at the top, the project and its line as they were, and the button works again", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  t.box.putFail = apiErr(400, { error: 'profile "infra-terraform": something the server invented' });
  assert.strictEqual(await boxBtn(t).click(), false);
  assert.strictEqual(texts(t.els["pfv-in"], "pfv-err").length, 1);
  assert.strictEqual(t.run("pfvState").doc.runtime, "host");
  assert.ok(lineNode(t));
  t.box.putFail = null;
  assert.strictEqual(await boxBtn(t).click(), true);
  assert.strictEqual(t.box.puts[t.box.puts.length - 1].runtime, "box");
  assert.deepStrictEqual(texts(t.els["pfv-in"], "pfv-err"), []);
});

test("Open on Box instead over a project changed elsewhere writes nothing over it: it says so and shows what is stored now", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  t.box.docs["infra-terraform"] = Object.assign({}, t.box.docs["infra-terraform"], { tokens: ["grafana-prod", "k8s-ro"], rev: "r9" });
  t.box.putFail = apiErr(409, { error: "the profile changed", code: "profile_changed" });
  assert.strictEqual(await boxBtn(t).click(), false);
  assert.strictEqual(texts(t.els["pfv-in"], "pfv-err").length, 1);
  assert.strictEqual(t.run("pfvState").doc.rev, "r9", "the page holds what is stored now, so the next press is not refused for this one");
  t.box.putFail = null;
  assert.strictEqual(await boxBtn(t).click(), true);
  assert.deepStrictEqual(t.box.puts[t.box.puts.length - 1].tokens, ["grafana-prod", "k8s-ro"]);
});

test("one press at a time, and no edit opens over it: a second press and Edit while it is out do nothing", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  let release;
  const gate = new Promise((r) => { release = r; });
  const real = t.box.api;
  t.box.api = async (p, o) => { if (o && o.method === "PUT") await gate; return real(p, o); };
  const first = boxBtn(t).click();
  assert.strictEqual(await t.box.pfcOpenOnBox(boxBtn(t)), false);
  assert.strictEqual(t.box.pfvOpenBlock("more"), false);
  assert.deepStrictEqual(Object.keys(t.run("pfvState").edits), [], "no block opens under a save that redraws the page");
  release();
  assert.strictEqual(await first, true);
  assert.strictEqual(t.box.puts.length, 1);
});

test("no button where the tier is not the user's to change here, or there is no box: config.json's project, Desk, no Docker; the line stays", async () => {
  const conf = page({ profiles: PROFILES.map((p) => (p.name === "claude" ? Object.assign({}, p, { tokens: ["grafana-prod"] }) : p)) });
  conf.box.docs.claude = Object.assign({}, DOCS.claude, { tokens: ["grafana-prod"] });
  await conf.box.pfvShow("claude");
  assert.ok(lineNode(conf), "config.json's project opens on Host as well");
  assert.strictEqual(boxBtn(conf), undefined);
  const desk = page({ profiles: PROFILES.concat([view("desk", { desk: true, source: "builtin", editable: true, runtime: "host", tokens: ["grafana-prod"], locked: ["runtime", "default_cwd"] })]) });
  desk.box.docs.desk = { name: "desk", bin: "claude", runtime: "host", tokens: ["grafana-prod"], rev: "r7" };
  await desk.box.pfvShow("desk");
  assert.ok(lineNode(desk));
  assert.strictEqual(boxBtn(desk), undefined, "Desk's tier is fixed");
  const none = withToken({ boxRuntime: "", boxUnavailableReason: "Docker is not installed" });
  await none.box.pfvShow("infra-terraform");
  assert.ok(lineNode(none));
  assert.strictEqual(boxBtn(none), undefined, "there is no Box to open it on");
});

// --- leftover keys beside the token (design 2026-12-30, Part 3; pfv-leftover.js has the words and when it asks) ----------------------
const LEFT = { found: [{ name: "GRAFANA_TOKEN", file: "~/.zshrc", path: "/home/you/.zshrc", line: 12 }], server: [], unread: [], capped: false };
const LEFT_TEXT = "GRAFANA_TOKEN is also set in ~/.zshrc:12. Delete that line to use only this one.";
const leftNodes = (t) => byCls(t.els["pfv-in"], "pfv-leftover").filter((n) => n.children.length > 0);
const leftText = (t) => texts(t.els["pfv-in"], "pfv-leftover").join("");
const withLeftover = (over, doc) => {
  const t = withToken(Object.assign({ copyPath: (p) => { t.box.copied.push(p); } }, over), doc);
  t.box.leftovers = () => LEFT;
  return t;
};

test("Access of a Host project names the file that still sets its key, under the token and before the Host line", async () => {
  const t = withLeftover({}, { tokens: ["grafana-prod", "k8s-ro"] });
  await t.box.pfvShow("infra-terraform");
  await settleN();
  assert.deepStrictEqual(t.box.loGets, ["/api/profiles/infra-terraform/leftovers"]);
  assert.strictEqual(leftNodes(t).length, 1);
  const node = leftNodes(t)[0];
  // In the Tokens row, after its names; the rows come before the Host line.
  const row = node.parent.parent;
  assert.strictEqual(texts(row, "pfv-ak")[0], "Tokens");
  assert.strictEqual(node.parent.children[node.parent.children.length - 1], node);
  assert.strictEqual(node.parent.children.length, 3);
  const kids = lineNode(t).parent.children;
  assert.ok(kids.indexOf(row.parent) >= 0 && kids.indexOf(row.parent) < kids.indexOf(lineNode(t)));
  assert.strictEqual(texts(node, "pfv-hint")[0], LEFT_TEXT + "Copy");
  clickBtn(node, "Copy");
  assert.deepStrictEqual(t.box.copied, ["/home/you/.zshrc:12"]);
});

test("Access in edit has the lines right after the last token row, before the folders and the Host line", async () => {
  const t = withLeftover({}, { tokens: ["grafana-prod", "k8s-ro"] });
  await t.box.pfvShow("infra-terraform");
  await settleN();
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "folder" }) !== false, true);
  assert.strictEqual(leftNodes(t).length, 1);
  const list = byCls(blockOf(t, "access"), "pfv-rows")[0].children;
  const at = list.indexOf(leftNodes(t)[0]);
  assert.deepStrictEqual(list.map((n) => (hasCls("pfv-leftover")(n) ? "leftover" : texts(n, "pfv-k")[0])), ["Token", "Token", "leftover", "Folder"]);
  assert.strictEqual(at, 2);
  const kids = byCls(blockOf(t, "access"), "pfv-rows")[0].parent.children;
  assert.ok(kids.indexOf(byCls(blockOf(t, "access"), "pfv-rows")[0]) < kids.indexOf(lineNode(t)));
  assert.strictEqual(t.box.loGets.length, 1, "neither opening the block nor a repaint of it asks again");
});

test("it asks once while the project stays on screen and again when it is shown anew; a Box project is never asked about", async () => {
  const t = withLeftover();
  await t.box.pfvShow("infra-terraform");
  await settleN();
  t.box.pfvRender();
  t.box.pfvRender();
  assert.strictEqual(t.box.loGets.length, 1);
  assert.match(leftText(t), /also set in/);
  // Shown again with nothing changed, so nothing is redrawn: the key is gone, and so is its line.
  t.box.leftovers = () => ({ found: [], server: [], unread: [], capped: false });
  await t.box.pfvShow("infra-terraform");
  await settleN();
  assert.strictEqual(t.box.loGets.length, 2);
  assert.strictEqual(leftNodes(t).length, 0);
  await t.box.pfvShow("aws-ops");
  await settleN();
  assert.strictEqual(t.box.loGets.length, 2, "a Box project with tokens");
  await t.box.pfvShow("infra-terraform");
  await settleN();
  assert.strictEqual(t.box.loGets.length, 3);
});

test("a leftover answer for the project the user left is not drawn on the one now on screen", async () => {
  const t = withLeftover();
  let release;
  t.box.leftovers = () => new Promise((r) => { release = () => r(LEFT); });
  await t.box.pfvShow("infra-terraform");
  await settleN();
  const left = byCls(t.els["pfv-in"], "pfv-leftover")[0];
  assert.ok(left, "the first project's place for the lines");
  await t.box.pfvShow("aws-ops");
  release();
  await settleN();
  assert.strictEqual(left.children.length, 0, "the answer is dropped, not drawn where nobody sees it");
  assert.strictEqual(leftNodes(t).length, 0);
  assert.doesNotMatch(t.els["pfv-in"].textContent, /also set in/);
});

test("Open on Box instead takes the leftover lines away with the Host line", async () => {
  const t = withLeftover();
  t.box.rowFor = (d) => Object.assign({}, PROFILES[2], { name: d.name, runtime: d.runtime, tokens: d.tokens, network: "allowlist" });
  await t.box.pfvShow("infra-terraform");
  await settleN();
  assert.strictEqual(leftNodes(t).length, 1);
  assert.strictEqual(await boxBtn(t).click(), true);
  assert.strictEqual(leftNodes(t).length, 0);
  assert.strictEqual(t.box.loGets.length, 1);
});

// The switch under the rows says what a box's list does; a project that stays on Host has no list and no box, so it says that instead.
const NET_BOX = "Private, tailnet and host addresses stay blocked either way.";
const NET_BOX_ON = "The agent could then send this project's credentials to any website. Every host it contacts is logged in Activity.";
const NET_HOST = "Host limits no website. Ticking this makes New session open on Box.";
const NET_HOST_ON = "Host limits no website. Saving this makes New session open on Box.";
const netLines = (t) => texts(blockOf(t, "access"), "pfv-check-d").concat(texts(blockOf(t, "access"), "pfv-consq"));
const withDrops = (t) => {
  t.box.profiles = t.box.profiles.map((p) => (p.name === "infra-terraform" ? Object.assign({}, p, { host_drops: ["DOCKER_HOST (box only)"] }) : p));
  return t;
};

test("Allow any public website on a project that stays on Host: one line says Host limits none and what the tick does, and the save does it", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.deepStrictEqual(netLines(t), [NET_HOST]);
  tick(t, "egress_open", true);
  assert.deepStrictEqual(netLines(t), [NET_HOST_ON], "no claim that a tick opens what is open already");
  await saveBlock(t, "access");
  assert.deepStrictEqual([t.box.puts[0].runtime, t.box.puts[0].egress_open], ["box", true], "what the line said");
  assert.deepStrictEqual(movedLines(t), [MOVED_WEBSITES]);
  // Without a credential it is the same: Host limits none.
  const bare = hostInfra();
  await bare.box.pfvShow("infra-terraform");
  edit(bare, "access");
  assert.deepStrictEqual(netLines(bare), [NET_HOST]);
});

test("Allow any public website keeps a box's words where a box is what New session opens: a Box project, and one something keeps off Host", async () => {
  for (const [t, name] of [[cloudPage(), "aws-ops"], [withDrops(withToken()), "infra-terraform"]]) {
    await t.box.pfvShow(name);
    edit(t, "access");
    tick(t, "egress_open", true);
    assert.deepStrictEqual(netLines(t), [NET_BOX, NET_BOX_ON], name);
  }
});

test("Access in edit follows the credentials in the form: the line comes with the first one, before Save, and goes with the last", async () => {
  const t = hostInfra();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.strictEqual(lineNode(t), undefined, "none yet");
  clickBtn(blockOf(t, "access"), "Cancel");
  await addToken(t);
  assert.ok(lineNode(t), "said before Save");
  assert.match(rowFor(t, "access", "Token", "grafana-prod").textContent, /For grafana\.acme\.example\.com/, "in the row's words too");
  assert.strictEqual(boxBtn(t).disabled, true, "the button waits for the form");
  assert.strictEqual(t.box.puts.length, 0);
  byText(rowFor(t, "access", "Token", "grafana-prod"), "button", "Remove")[0].click();
  assert.strictEqual(lineNode(t), undefined, "the form holds none again");
  // One that holds a credential, with its removal pending.
  const held = withToken();
  await held.box.pfvShow("infra-terraform");
  edit(held, "access");
  assert.ok(lineNode(held));
  byText(rowFor(held, "access", "Token", "grafana-prod"), "button", "Remove")[0].click();
  assert.strictEqual(lineNode(held), undefined);
  // The first credential of a project that names no tier moves it to Box: "opens on Host" would be false.
  const bare = bareInfra();
  await addToken(bare);
  assert.strictEqual(lineNode(bare), undefined);
  assert.strictEqual(boxBtn(bare), undefined);
});

test("typing a GitHub owner into a Host project shows the line at once, and clearing it takes the line away; the input is never drawn again", async () => {
  const t = hostInfra();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.strictEqual(t.box.pfvAddRow("access", { kind: "github", login: "app:acme-app" }), true);
  const owner = field(t, "gh:0:owner"), repos = field(t, "gh:0:repos");
  assert.strictEqual(lineNode(t), undefined, "a blank row is no credential");
  typeInto(repos, "payments-api");
  assert.strictEqual(lineNode(t), undefined, "nor is one that names nobody");
  typeInto(owner, "c");
  assert.ok(lineNode(t), "with the first letter");
  assert.strictEqual(boxBtn(t).disabled, true);
  typeInto(owner, "culiops");
  assert.ok(lineNode(t));
  typeInto(owner, "");
  assert.strictEqual(lineNode(t), undefined);
  assert.strictEqual(boxBtn(t), undefined);
  assert.strictEqual(field(t, "gh:0:owner"), owner, "the same input, so the caret stays where it is");
  // The first credential of a project that names no tier moves it to Box.
  const bare = bareInfra();
  await bare.box.pfvShow("infra-terraform");
  edit(bare, "access");
  assert.strictEqual(bare.box.pfvAddRow("access", { kind: "github", login: "app:acme-app" }), true);
  typeInto(field(bare, "gh:0:owner"), "culiops");
  assert.strictEqual(lineNode(bare), undefined);
});

test("the line goes while the same form holds what its save takes to Box, a website, a folder or the network switch, and comes back with it gone", async () => {
  const t = withToken();
  await t.box.pfvShow("infra-terraform");
  edit(t, "access");
  assert.ok(lineNode(t));
  for (const [what, key] of [[{ kind: "domain" }, "domain:0"], [{ kind: "folder" }, "folder:0"]]) {
    assert.strictEqual(t.box.pfvAddRow("access", what), true);
    const input = field(t, key);
    assert.ok(lineNode(t), key + ": a blank row is sent as nothing");
    typeInto(input, what.kind === "folder" ? "/home/you/docs" : "api.example.com");
    assert.strictEqual(lineNode(t), undefined, key);
    assert.strictEqual(boxBtn(t), undefined, key);
    assert.strictEqual(field(t, key), input, "not drawn again");
    typeInto(input, "");
    assert.ok(lineNode(t) && boxBtn(t), key + " cleared");
  }
  tick(t, "egress_open", true);
  assert.strictEqual(lineNode(t), undefined);
  tick(t, "egress_open", false);
  assert.ok(lineNode(t));
});

test("a project saved as Host that something else keeps on Box is asked with its first credential: its box gets a list", async () => {
  const t = withDrops(hostInfra({ keepReply: KEEP_REPLY }));
  await addSandbox(t);
  assert.strictEqual(t.box.keepPosts.length, 1);
  assert.ok(keepPanelOf(t));
  await keepClick(t, "Save with 2 websites");
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual([t.box.puts[0].runtime, t.box.puts[0].egress_allow], ["box", ["pypi.org", "files.pythonhosted.org"]], "websites need Box named");
  assert.deepStrictEqual(movedLines(t), [], "New session opened it on Box before this save as well");
  // The same with a website added by hand.
  const h = withDrops(withToken());
  await h.box.pfvShow("infra-terraform");
  edit(h, "access");
  addWebsite(h);
  await saveBlock(h, "access");
  assert.strictEqual(h.box.puts[0].runtime, "box");
  assert.deepStrictEqual(movedLines(h), []);
  // Without them nothing needs the tier changed.
  const w = withDrops(hostInfra({ keepReply: KEEP_REPLY }));
  await addSandbox(w);
  await keepClick(w, "Save without them");
  assert.deepStrictEqual([w.box.puts[0].runtime, w.box.puts[0].egress_allow, w.box.puts[0].aws_connections], ["host", undefined, ["sandbox"]]);
  assert.deepStrictEqual(movedLines(w), []);
});

test("Websites of a Host project claims no list: the same words with credentials and without", async () => {
  const line = async (t) => {
    await t.box.pfvShow("infra-terraform");
    const row = byCls(blockOf(t, "access"), "pfv-arow").find((r) => texts(r, "pfv-ak")[0] === "Websites");
    return texts(row, "pfv-aval")[0];
  };
  assert.strictEqual(await line(withToken()), "Any public website");
  assert.strictEqual(await line(hostInfra()), "Any public website");
  // Its first credential still moves this one to Box, where the list starts.
  assert.strictEqual(await line(bareInfra()), "Any public website (a list starts once it holds credentials)");
});


// F12 (spec §6 words table, Task 16 J3b): the website paths say "Website", never "Domain", "allowed hosts" or "allowlist".
test("F12: + Add access offers Website, its row is labelled Website, and its one help line gives an example", async () => {
  const t = cloudPage();
  await t.box.pfvShow("aws-ops");
  clickBtn(blockOf(t, "access"), "+ Add access");
  const names = byCls(blockOf(t, "access"), "pfv-opt").map((b) => texts(b, "pfv-opt-t")[0]);
  assert.ok(names.includes("Website") && !names.some((x) => /Domain/.test(x)), JSON.stringify(names));
  optBtn(t, "access", "Website").click();
  const input = field(t, "domain:2");
  const row = input.parent.parent;
  assert.strictEqual(texts(row, "pfv-k")[0], "Website", "the kind column");
  assert.strictEqual(byCls(input.parent, "pfv-sr")[0].textContent, "Website", "the field's label");
  assert.deepStrictEqual(texts(input.parent, "pfv-hint"), ["A website, e.g. api.example.com or *.example.com."]);
  assert.doesNotMatch(blockOf(t, "access").textContent, /Domain|allowed hosts|allowlist|internet hosts/);
});

// F12 residual (spec §6 words table): the phone editor's websites field says Websites, never "hosts" or "allowlist".
test("F12: the phone editor's websites field is labelled in website words", () => {
  const html = fs.readFileSync(path.join(__dirname, "..", "static", "index.html"), "utf8");
  const m = /<label class="flab" for="pf-egress-allow">([^<]*)<\/label>/.exec(html);
  assert.ok(m, "the phone editor's websites label");
  assert.strictEqual(m[1], "Extra websites this box may reach (one per line, exact or *.suffix)");
});

// #424: a refused merge's Merge row has a Review link to the panel its reason is in.
test("the Settings Merge row of a refused merge draws Review, which opens the flagged files or the host-run files of that branch", async () => {
  for (const [reason, state, want] of [["flagged", "flagged", { cloneOf: "/home/you/work/k8s-gitops" }], ["guarded", "hostrun", { profile: "gitops-clone", branch: "main", of: "/home/you/work/k8s-gitops" }], ["filter", "hostrun", { profile: "gitops-clone", branch: "main", of: "/home/you/work/k8s-gitops" }]]) {
    const merge = { at: "2026-12-09T10:00:00Z", branch: "main", to: "c1", reason, paths: ["a/<b>.sh"], merged: false };
    const prof = view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", auto_return: true, merge_home: true, not_home: { at: "2026-12-09T10:00:00Z", merge } });
    const t = page({ profiles: [prof] });
    const opened = [];
    t.box.openHandback = (sel) => opened.push(sel);
    const real = t.box.api;
    t.box.api = async (p, o) => (p === "/api/profiles/gitops-clone" ? { name: "gitops-clone", bin: "claude", runtime: "box" } : real(p, o));
    await t.box.pfvShow("gitops-clone");
    const ws = byCls(t.els["pfv-in"], "pfv-block").find((b) => b.dataset.block === "folder");
    const links = byCls(ws, "safety-home").filter((b) => b.textContent === "Review");
    assert.strictEqual(links.length, 1, reason);
    assert.match(links[0].className, /\bbtn-ghost\b/);
    assert.match(links[0].className, /\bpfv-merge-home\b/);
    links[0].click();
    assert.deepStrictEqual(JSON.parse(JSON.stringify(opened)), [want], reason);
    assert.ok(byCls(ws, "pfv-rsub").some((n) => n.textContent.includes("a/<b>.sh")), "the path stays text in the sub-line");
  }
});

test("the Settings Merge row has no Review for a merge that happened or a refusal with no panel of its own", async () => {
  for (const merge of [{ at: "t", branch: "main", merged: true, commits: 1, files: 1 }, { at: "t", branch: "main", to: "c1", reason: "dirty", merged: false }]) {
    const prof = view("gitops-clone", { default_cwd: "/home/you/box-clones/k8s-gitops", clone_of: "/home/you/work/k8s-gitops", auto_return: true, merge_home: true, not_home: { at: "t", merge } });
    const t = page({ profiles: [prof] });
    const real = t.box.api;
    t.box.api = async (p, o) => (p === "/api/profiles/gitops-clone" ? { name: "gitops-clone", bin: "claude", runtime: "box" } : real(p, o));
    await t.box.pfvShow("gitops-clone");
    const ws = byCls(t.els["pfv-in"], "pfv-block").find((b) => b.dataset.block === "folder");
    assert.strictEqual(byCls(ws, "safety-home").length, 0);
  }
});

// --- what apps of the project may also read on GitHub (app_permissions) ---------------------------------------------------------------

const ALSO = "Apps may also read: Dependabot alerts";
const ALERTS_DOC = { github: Object.assign({}, CLOUD_DOC.github, { app_permissions: { vulnerability_alerts: "read" } }) };
const alsoRow = (t) => rowFor(t, "access", "GitHub", ALSO);

test("what apps may also read is a line of the GitHub part, and stays when another field of the block is saved", async () => {
  const t = cloudPage({}, ALERTS_DOC);
  await t.box.pfvShow("aws-ops");
  assert.strictEqual(readLine(t, ALSO).textContent, ALSO + " Remove");
  edit(t, "access");
  assert.strictEqual(byText(alsoRow(t), "button", "Remove").length, 1);
  assert.ok(unsavedNote(t).hidden, "opening a form is no change");
  typeInto(field(t, "gh:0:repos"), "payments-api, runbooks");
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].github, { owners: [{ owner: "culiops", app: "acme-app", repos: ["payments-api", "runbooks"] }], egress_allow: ["extra.example.com"], app_permissions: { vulnerability_alerts: "read" } });
  // A block that has nothing to do with it.
  edit(t, "more");
  pickModel(t, "claude-sonnet-5");
  await saveBlock(t, "more");
  assert.deepStrictEqual(t.box.puts[1].github.app_permissions, { vulnerability_alerts: "read" });
});

test("Remove takes it away with Save, from the page and from the form; Undo keeps it", async () => {
  const t = cloudPage({}, ALERTS_DOC);
  await t.box.pfvShow("aws-ops");
  byText(readLine(t, ALSO), "button", "Remove")[0].click();
  assert.ok(alsoRow(t).className.includes("pfv-removed"), "the block is open, and it is pending");
  assert.strictEqual(unsavedNote(t).hidden, false);
  assert.strictEqual(t.box.puts.length, 0);
  byText(alsoRow(t), "button", "Undo")[0].click();
  assert.ok(unsavedNote(t).hidden);
  byText(alsoRow(t), "button", "Remove")[0].click();
  await saveBlock(t, "access");
  assert.deepStrictEqual(t.box.puts[0].github, CLOUD_DOC.github);
  assert.strictEqual(readLine(t, ALSO), undefined);
});

test("with the last owner it goes too, and a project that was read only has no Remove", async () => {
  const t = cloudPage({}, ALERTS_DOC);
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(rowFor(t, "access", "GitHub", "culiops"), "button", "Remove")[0].click();
  assert.strictEqual(alsoRow(t), undefined);
  await saveBlock(t, "access");
  assert.ok(!("github" in t.box.puts[0]));
  const ro = cloudPage({ profiles: [PROFILES[0], cloudView({ editable: false, source: "config" }), PROFILES[2], PROFILES[3]] }, ALERTS_DOC);
  await ro.box.pfvShow("aws-ops");
  assert.strictEqual(readLine(ro, ALSO).textContent, ALSO);
});

test("Duplicate: what apps may also read is among what the copy gets, in the page's words, and goes into the copy", async () => {
  const t = cloudPage({}, ALERTS_DOC);
  await t.box.pfvShow("aws-ops");
  await dupFromMenu(t);
  const names = cloudNames(t);
  assert.strictEqual(names.filter((n) => n === ALSO).length, 1);
  assert.strictEqual(names.indexOf(ALSO), names.findIndex((n) => n.startsWith("culiops")) + 1, "right after the owners");
  typeName(t, "aws-ops-copy");
  await btn(t, "Create copy").click();
  assert.deepStrictEqual(t.box.posts[0].github.app_permissions, { vulnerability_alerts: "read" });
  // A project without it has no such line; a copy that runs on this machine keeps the binding, so it has it too.
  const none = cloudPage();
  await none.box.pfvShow("aws-ops");
  await dupFromMenu(none);
  assert.doesNotMatch(rootOf(none).textContent, /Apps may also read/);
  const host = cloudPage({}, ALERTS_DOC);
  await host.box.pfvShow("aws-ops");
  await dupFromMenu(host);
  assert.match(rootOf(host).textContent, /Apps may also read/);
  pickTier(host, "host");
  assert.match(rootOf(host).textContent, /Apps may also read/);
});

test("what apps may also read, taken away by itself, asks for no new box", async () => {
  const t = cloudPage({}, ALERTS_DOC);
  await t.box.pfvShow("aws-ops");
  edit(t, "access");
  byText(alsoRow(t), "button", "Remove")[0].click();
  const one = t.run("pfcAccessNote(pfvState.edits.access, pfvEditCtx())");
  assert.strictEqual(one, "", "no session has it, so no box has to start again for it");
});
