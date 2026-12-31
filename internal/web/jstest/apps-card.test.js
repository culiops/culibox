"use strict";
// pfv-apps.js (apps phase 1, task F2): the project page's Apps block, one card per app of the project. The real profilepage.js and its
// model scripts run in a vm context with NO require (as the browser runs them) against the minimal fake DOM pfv-library.test.js uses;
// appsmodel.js and pfv-apps.js load beside them. The card JSON is the server's (internal/web/apps_api.go appCard).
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
  get offsetHeight() { return 0; }
  set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = String(v); }
  setAttribute(k, v) { this.attrs[k] = String(v); if (k === "class") this.className = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  appendChild(c) { if (typeof c === "string") c = new Text(c); if (c.parent) c.parent.children.splice(c.parent.children.indexOf(c), 1); c.parent = this; this.children.push(c); return c; }
  append(...cs) { cs.forEach((c) => this.appendChild(c)); }
  replaceChildren(...cs) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = ""; cs.forEach((c) => this.appendChild(c)); }
  addEventListener(ev, fn) { (this.handlers[ev] = this.handlers[ev] || []).push(fn); }
  contains(n) { for (let x = n; x; x = x.parent) if (x === this) return true; return false; }
  focus() {
    if (!["input", "select", "textarea", "button"].includes(this.tag) && !("tabindex" in this.attrs)) return;
    if (this.disabled) return;
    Node.focused = this;
  }
  scrollIntoView(o) { Node.scrolled.push([this, o]); }
  click() { if (this.disabled) return undefined; if (this.onclick) return this.onclick({ target: this }); return undefined; }
  all(pred, out = []) { for (const c of this.children) { if (!(c instanceof Node)) continue; if (pred(c)) out.push(c); c.all(pred, out); } return out; }
}
Node.scrolled = [];
const hasCls = (cls) => (n) => n.className.split(/\s+/).includes(cls);
const byCls = (root, cls) => root.all(hasCls(cls));
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const buttons = (root) => root.all((n) => n.tag === "button");
const btn = (root, label) => buttons(root).find((b) => b.textContent.trim() === label);
// The run buttons of a card: its actions row (the run time's Change time is a control of its own line).
// (Turn off / Turn on are the card's power control, not a run button.)
const runBtns = (c) => buttons(c).filter((b) => !["Change time", "Turn off", "Turn on"].includes(b.textContent));

const ACCT = require("../static/accounts.js");
const PENDING = require("../static/pending.js");
const SCHEMA = () => { const p = require("../static/profileform.js").schemaPin(); p.pin("sch-1"); return p; };
const tick = async (n) => { for (let i = 0; i < (n || 3); i++) await new Promise((r) => setImmediate(r)); };

const doc = (over) => Object.assign({ name: "infra-prod", bin: "claude", runtime: "box", default_cwd: "/home/agent/work", rev: "r1" }, over);
const row = (over) => Object.assign({ name: "infra-prod", editable: true, source: "runtime", runtime: "box", bin: "claude", claude: true, default_cwd: "/home/agent/work" }, over);

const card = (over) => Object.assign({
  app: "cost-watch", project: "infra-prod", version: "1.0.0", in_catalog: true, summary: "Weekly AWS cost findings", enabled: true,
  state: "trial", state_text: "Waiting for your trial and approval", approved: false, problems: [], run_now_left: 3,
  open_findings: 0, sso_connections: [],
  schedule: { cron: "0 7 * * 1", default: "0 7 * * 1", hhmm: "07:00", time_editable: true, missed: "catch_up_once", next: "2026-12-21T07:00:00+07:00", zone: "+07" },
}, over);
const RUN = { id: "fedcba9876543210", trigger: "trial", state: "succeeded", class: "ok", created: "2026-12-18T14:00:00+07:00", ended: "2026-12-18T14:09:30+07:00", cost_usd: 0.42 };
const DETAIL = {
  run: RUN, steps: [], map: [], has_report: true, declared_is_current: true,
  measured: { hosts_reached: { "api.anthropic.com": 2 }, declared_hosts: [], paid: [], charged_usd: 0.06, agent_cost_usd: 0.42, agent_budget_usd: 1,
    not_narrowed: [], declared_actions: {}, mints: [{ connection: "prod", outcome: "ok", full_access: false, count: 2 }], mints_truncated: false },
};

// One page: the real model scripts, profilepage.js and the Apps block's scripts, and stand-ins for what app.js, shell.js and credentials.js own.
// o.phone: the Settings dialog is the phone's modal (no .as-page), with the phone editor's Apps host.
function page(over, o) {
  const opts = o || {};
  const calls = [];
  const els = { "pf-navlist": new Node("div"), "pfv-in": new Node("div"), "settings-modal": new Node("dialog"), "pf-apps-block": new Node("div"), "pf-apps-list": new Node("div") };
  els["pf-apps-block"].hidden = true;
  if (!opts.phone) els["settings-modal"].classList.add("as-page");
  // The phone's editor is on screen: the Settings dialog is open and drilled into the project (app.js editProfile: class "editing").
  if (opts.phone) { els["settings-modal"].open = true; els["settings-modal"].classList.add("editing"); }
  const dom = {
    createElement: (t) => new Node(t), createElementNS: (_ns, t) => new Node(t), createTextNode: (t) => new Text(t),
    getElementById: (id) => els[id] || els["pfv-in"].all((n) => n.id === id)[0] || null,
    // keptview.js finds its sections on the page by their class.
    querySelectorAll: (sel) => els["pfv-in"].all((n) => n.className.split(/\s+/).includes(sel.slice(1))),
    listeners: {}, addEventListener(ev, fn) { (dom.listeners[ev] = dom.listeners[ev] || []).push(fn); },
    // As a browser does: a control that was taken off the page has lost the keyboard, and the body has it.
    get activeElement() { return Node.focused && Object.values(els).some((e) => e.contains(Node.focused)) ? Node.focused : dom.body; },
    body: new Node("body"),
    // Only the attribute selector [name="value"] on dataset is asked here.
    querySelector: (sel) => {
      const m = /^\[data-([a-z]+)="([^"]*)"\]$/.exec(sel);
      assert.ok(m, "a data attribute's selector: " + sel);
      for (const e of Object.values(els)) { const hit = e.all((n) => n.dataset[m[1]] === m[2])[0]; if (hit) return hit; }
      return null;
    },
    hidden: false,
  };
  Node.focused = null;
  Node.scrolled = [];
  const box = Object.assign({
    document: dom, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number,
    console: { log: console.log, error: console.error, info: console.info, debug: console.debug, warn: (...a) => { box.warns.push(a.join(" ")); } },
    // Timers are recorded, never run by themselves: a test fires the ones planned so far (box.fire()). clearTimeout takes one off the list.
    timers: [], timerN: 0,
    setTimeout: (fn, ms) => { const id = ++box.timerN; box.timers.push({ id, fn, ms }); return id; },
    clearTimeout: (id) => { box.timers = box.timers.filter((x) => x.id !== id); },
    fire: () => { const t = box.timers.splice(0); t.forEach((x) => x.fn()); },
    warns: [],
    window: { HOME_DIR: "/home/agent" }, cloneUnavailable: "", pageLeaveHook: null,
    profiles: [row()], profilesLoaded: true, selectedProfile: "", metaLoaded: true,
    boxRuntime: "runc", boxUnavailableReason: "", bundleImports: true, optionDefs: [],
    accountsCache: [], acctChoices: ACCT.acctChoices, acctCanonical: ACCT.acctCanonical, acctPickerValue: ACCT.acctPickerValue, ACCT_DEFAULT: ACCT.ACCT_DEFAULT,
    withPending: PENDING.withPending, puts: [], toasts: [], calls, asked: [], answer: true, docs: { "infra-prod": doc() }, revN: 1,
    pfSchema: SCHEMA(), awscEntries: [], stEntries: [], ghApps: [], pfCredsView: { store: { initialized: true, locked: false }, aws: [] }, secretSources: [],
    unattended: {}, // connection -> its view (GET /api/unattended/{connection})
    // The apps API as the server answers it.
    appsList: { apps: [], project_missing: false, vm_off_by_hand: false }, appsFail: null, catalog: [], posts: [], postFail: null, postReply: null, detail: DETAIL, detailFail: null, gets: [],
    refreshCredLists: async () => {},
    api: async (p, opt) => {
      const method = (opt && opt.method) || "GET";
      if (method === "GET" && p === "/api/library") return { entries: [], host: null };
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/kept$/.test(p)) return { stores: [] };
      if (method === "GET" && /^\/api\/profiles\/[^/]+\/branches$/.test(p)) return { repo: "/r", base: "main", branches: [], on_base: [] };
      if (method === "GET" && p.startsWith("/api/workspace/check?")) return null;
      if (method === "GET" && p.startsWith("/api/unattended/")) {
        box.gets.push([p, opt]);
        const v = box.unattended[decodeURIComponent(p.slice("/api/unattended/".length))];
        if (!v) throw Object.assign(new Error("not found"), { status: 404 });
        return v;
      }
      if (method === "GET" && p === "/api/apps") { box.gets.push([p, opt]); return { apps: box.catalog }; }
      if (method === "GET" && /^\/api\/projects\/[^/]+\/apps$/.test(p)) {
        box.gets.push([p, opt]);
        if (box.appsFail) throw box.appsFail;
        return JSON.parse(JSON.stringify(box.appsList));
      }
      if (method === "GET" && /^\/api\/projects\/[^/]+\/apps\/[^/]+\/runs\/[0-9a-f]+$/.test(p)) {
        box.gets.push([p, opt]);
        if (box.detailFail) throw box.detailFail;
        return box.detail;
      }
      if (method === "POST" && /^\/api\/projects\//.test(p)) {
        box.posts.push({ path: p, opt });
        if (box.postFail) throw box.postFail;
        if (box.postHold) await box.postHold;
        return box.postReply;
      }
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
    askChoice: async () => "confirm", askConfirm: async (q) => { box.asked.push(q); return box.answer; },
    openSpawnDialog: () => {}, setDialogError: () => {}, closeDialogFromUI: () => {},
    showToast: (m, x) => { box.toasts.push([m, x && x.error ? "error" : ""]); },
    copyText: (t, done) => { done(true); },
    createWsPicker: (x) => ({ value: () => "", set: () => {}, open: () => {}, close: () => {}, isOpen: () => false, destroy: () => {}, opts: x }),
    // credentials.js's sign-in flow (stand-ins; the names are pinned against credentials.js below).
    ssoStarts: [], ssoWatch: null,
    ssoSourceStart: async (profile) => { box.ssoStarts.push(profile); return { st: { state: "pending", uri: "https://device.sso.example.com", code: "ABCD-EFGH" } }; },
    ssoSourceWatch: (profile, hooks) => { box.ssoWatch = { profile, hooks }; return 7; },
    ssoFlowNodes: (sso, profile) => {
      const n = new Node("div"); n.className = "sso-flow"; n.textContent = profile + ":" + (sso && sso.st ? sso.st.state : sso && sso.state);
      if (!sso || !sso.st || !sso.st.uri) return [n];
      const a = new Node("a"); a.className = "lnk"; a.textContent = sso.st.uri; a.setAttribute("tabindex", "0");
      return [n, a];
    },
    awsErrText: (e) => e.message,
    pfPhoneAllowHost: async (name, host) => { calls.push("pfPhoneAllowHost:" + name + ":" + host); return "added"; },
    editProfile: async (name) => { calls.push("editProfile:" + name); return true; },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "kitmenu.js", "fsops.js", "handbackmodel.js", "workhome.js", "workmode.js", "sessionrow.js", "spawnpreview.js", "spawnform.js", "boxlogin.js", "tier.js", "profileform.js", "tierpick.js", "copydialog.js", "vmfolders.js", "importsmodel.js", "envrows.js", "profileview.js", "profileedit.js", "settingshead.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  for (const fn of ["buildSeg", "optApplies"]) new vm.Script(appFn(fn), { filename: "app.js:" + fn }).runInContext(ctx);
  new vm.Script(credFn("setDisabledReason"), { filename: "credentials.js:setDisabledReason" }).runInContext(ctx);
  for (const f of ["accessmodel.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js", "keephosts.js", "invisiblechars.js", "camehome.js", "safetyhome.js", "keptview.js", "camehomepage.js", "profilepage.js", "pfv-workspace.js", "pfv-leftover.js", "pfv-cloud.js", "pfv-advanced.js", "pfv-library.js", "appsmodel.js", "unattmodel.js", "unattended.js", "appsskills.js", "appsenable.js", "appsgithub.js", "pfv-apps.js", "pfv-new.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  return { box, els, calls, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const block = (t, id) => t.els["pfv-in"].all((n) => n.tag === "section" && n.dataset.block === id)[0];
const ids = (t) => t.els["pfv-in"].all((n) => n.tag === "section" && n.dataset.block).map((n) => n.dataset.block);
const show = async (over, o) => { const t = page(over, o); await t.box.pfvShow("infra-prod"); await tick(); return t; };
const apps = (t) => block(t, "apps");
const cardOf = (t, app) => byCls(apps(t), "pfapp-app").find((n) => n.dataset.app === app);
const list = (...cards) => ({ apps: cards, project_missing: false, vm_off_by_hand: false });

// ---- the block on the page -------------------------------------------------------------------------------------------------------------

test("no app and nothing in the catalog: no Apps block (an empty catalog); the page asked for the project's apps", async () => {
  const t = await show();
  assert.deepStrictEqual(ids(t), ["folder", "access", "library", "login", "more"]);
  assert.ok(t.box.gets.some(([p]) => p === "/api/projects/infra-prod/apps"));
  // Read with the page's signed-in session: same origin.
  for (const [, opt] of t.box.gets) assert.strictEqual(opt && opt.credentials, "same-origin");
});

test("a project with an app: the Apps block after Library, read-only (no Edit), one card per app", async () => {
  const t = await show({ appsList: list(card(), card({ app: "tag-audit", state: "approved", approved: true, state_text: "Approved: it runs on its schedule, and Run now works" })) });
  assert.deepStrictEqual(ids(t), ["folder", "access", "library", "apps", "login", "more"]);
  const sec = apps(t);
  assert.deepStrictEqual(texts(sec, "pfv-label"), ["Apps"]);
  assert.strictEqual(byCls(sec, "pfv-act")[0].children.filter((n) => n.tag === "button").length, 0, "no Edit: the block is read-only (R18)");
  assert.deepStrictEqual(byCls(sec, "pfapp-app").map((n) => n.dataset.app), ["cost-watch", "tag-audit"]);
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "pfapp-name"), ["cost-watch"]);
  assert.deepStrictEqual(texts(c, "chip"), ["Trial"]);
  assert.deepStrictEqual(texts(c, "pfapp-state"), ["Waiting for your trial and approval"]);
  assert.deepStrictEqual(runBtns(c).map((b) => b.textContent), ["Run trial (3 left today)"]);
  assert.deepStrictEqual(runBtns(cardOf(t, "tag-audit")).map((b) => b.textContent), ["Run now (3 left today)"]);
  // Every button is a real button, never a submit.
  for (const b of buttons(sec)) assert.strictEqual(b.type, "button");
  // The actions row wraps (the kit's .banner-acts), so a phone stacks the buttons instead of pushing them off screen.
  assert.ok(byCls(c, "banner-acts").length === 1);
});

test("a host project gets the block too: app steps run in boxes whatever the project's runtime", async () => {
  const t = await show({ profiles: [row({ runtime: "host" })], docs: { "infra-prod": doc({ runtime: "host" }) }, appsList: list(card()) });
  assert.deepStrictEqual(ids(t), ["folder", "access", "library", "apps", "login", "more"]); // library: a Host project has the block too (#485)
});

test("apps unavailable: the block says so in the server's words", async () => {
  const e = Object.assign(new Error("apps are not available: the apps store could not be opened (the CuliBox log says why)"), { status: 503, code: "apps_unavailable" });
  const t = await show({ appsFail: e });
  assert.deepStrictEqual(texts(apps(t), "pfapp-unavail"), ["Apps are not available: the apps store could not be opened (the CuliBox log says why)"]);
});

test("the catalog is read once; a forced read asks again and replaces it, and a failed one keeps what was read", async () => {
  const t = page({ catalog: [{ app: "a", fits: [] }] });
  await t.run("pfappLoadCatalog")();
  await t.run("pfappLoadCatalog")();
  assert.strictEqual(t.box.gets.filter((g) => g[0] === "/api/apps").length, 1);
  t.box.catalog = [{ app: "a", fits: ["infra-prod"] }];
  await t.run("pfappLoadCatalog")(true);
  assert.strictEqual(t.box.gets.filter((g) => g[0] === "/api/apps").length, 2);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.run("pfappCatalog"))), [{ app: "a", fits: ["infra-prod"] }]);
  const api = t.box.api;
  t.box.api = async (p, o) => { if (p === "/api/apps") throw new Error("down"); return api(p, o); };
  await t.run("pfappLoadCatalog")(true);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.run("pfappCatalog"))), [{ app: "a", fits: ["infra-prod"] }]);
});

test("a catalog app that is not on is listed; Turn on is F3's (no button until its hook is there)", async () => {
  const t = await show({ catalog: [{ app: "tag-audit", summary: "Find untagged resources", version: "1.0.0" }] });
  const sec = apps(t);
  assert.ok(sec, "the block shows for a catalog app");
  assert.deepStrictEqual(texts(sec, "pfapp-noton-name"), ["tag-audit"]);
  assert.strictEqual(buttons(sec).length, 0);
  assert.deepStrictEqual(texts(sec, "pfapp-nohook"), ["This needs a screen that is not built yet"]);
  assert.deepStrictEqual(t.box.warns.filter((w) => /hook/.test(w)), ['apps: no "enable" hook is registered, so this fix has no button']);
  const seen = [];
  t.run("pfappRegisterHook")("enable", (project, app) => seen.push([project, app]));
  t.run("pfappRepaint")();
  btn(apps(t), "Turn on").click();
  assert.deepStrictEqual(seen, [["infra-prod", "tag-audit"]]);
});

test("a Turn on refused after its dialog was gone: the words stand on the row of the app that is not on", async () => {
  const t = await show({ catalog: [{ app: "tag-audit", summary: "Find untagged resources", version: "1.0.0" }] });
  t.run("pfappLate")("infra-prod", "tag-audit", "This app is paused");
  const row = byCls(apps(t), "pfapp-noton")[0];
  assert.deepStrictEqual(texts(row, "pfv-ferr"), ["This app is paused"]);
  assert.strictEqual(byCls(row, "pfv-ferr")[0].getAttribute("role"), "alert");
  // Asked for again: the old refusal is over.
  t.run("pfappRegisterHook")("enable", () => {});
  t.run("pfappRepaint")();
  btn(apps(t), "Turn on").click();
  t.run("pfappRepaint")();
  assert.deepStrictEqual(texts(apps(t), "pfv-ferr"), []);
});

test("the hook registry refuses an unknown name and a second registration", () => {
  const t = page();
  const reg = t.run("pfappRegisterHook");
  reg("confirm", () => {});
  assert.throws(() => reg("confirm", () => {}), /twice/);
  assert.throws(() => reg("launch", () => {}), /unknown/);
});

// ---- Run trial, Run now, Approve -----------------------------------------------------------------------------------------------------

const postsOf = (t) => t.box.posts.map((x) => [x.path, x.opt.method, x.opt.credentials, x.opt.headers && x.opt.headers["Content-Type"], x.opt.body]);

test("Run trial asks first, then POSTs …/trial from the signed-in page (same origin, JSON) and draws the card it gets back", async () => {
  const t = await show({ appsList: list(card()), postReply: { app: card({ state: "running", state_text: "Running its trial", running: Object.assign({}, RUN, { state: "running" }), run_now_left: 2 }) } });
  btn(cardOf(t, "cost-watch"), "Run trial (3 left today)").click();
  await tick();
  assert.strictEqual(t.box.asked.length, 1);
  assert.strictEqual(t.box.asked[0].confirmLabel, "Run trial");
  assert.deepStrictEqual(Array.from(t.box.asked[0].notes), [], "no SSO connection: no SSO line");
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/trial", "POST", "same-origin", "application/json", "{}"]]);
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "pfapp-state"), ["Running its trial"]);
  assert.strictEqual(runBtns(c).length, 0);
});

test("Run trial's confirm carries the founder's SSO line when the card names an SSO connection; Cancel posts nothing", async () => {
  const t = await show({ appsList: list(card({ sso_connections: ["prod"] })), answer: false });
  btn(cardOf(t, "cost-watch"), "Run trial (3 left today)").click();
  await tick();
  assert.deepStrictEqual(Array.from(t.box.asked[0].notes), ["Unattended runs need your AWS sign-in to still be live. The default sign-in lasts 8 hours; your admin can extend it in IAM Identity Center (up to 90 days)."]);
  assert.deepStrictEqual(t.box.posts, []);
});

test("Run now POSTs …/run at once; a refusal shows its words on the card and the cards are read again", async () => {
  const approved = card({ state: "approved", approved: true, state_text: "Approved: it runs on its schedule, and Run now works" });
  const t = await show({ appsList: list(approved), postFail: Object.assign(new Error("Run now is limited to 3 runs a day, and today's are used; the schedule still runs"), { status: 409, code: "refused" }) });
  const before = t.box.gets.length;
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/run", "POST", "same-origin", "application/json", "{}"]]);
  assert.deepStrictEqual(t.box.asked, []);
  const err = byCls(cardOf(t, "cost-watch"), "pfv-ferr")[0];
  assert.strictEqual(err.textContent, "Run now is limited to 3 runs a day, and today's are used; the schedule still runs");
  assert.strictEqual(err.getAttribute("role"), "alert");
  assert.ok(t.box.gets.length > before, "read again after a refusal");
});

test("a run button is off while its POST is out: a second click sends nothing", async () => {
  let release;
  const t = await show({ appsList: list(card({ state: "approved", approved: true })), postHold: new Promise((r) => { release = r; }), postReply: { app: card({ state: "approved", approved: true, run_now_left: 2 }) } });
  const b = btn(cardOf(t, "cost-watch"), "Run now (3 left today)");
  b.click();
  await tick();
  // An AWS sign-in can be renewed before the run starts, so the button says at once that it is on its way.
  const again = btn(cardOf(t, "cost-watch"), "Starting…");
  assert.strictEqual(again.disabled, true);
  assert.strictEqual(again.getAttribute("aria-busy"), "true");
  again.onclick();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  release();
  await tick();
  assert.deepStrictEqual(runBtns(cardOf(t, "cost-watch")).map((x) => [x.textContent, x.disabled]), [["Run now (2 left today)", false]]);
});

test("no runs left today: the button is drawn off with the reason", async () => {
  const t = await show({ appsList: list(card({ run_now_left: 0 })) });
  const b = btn(cardOf(t, "cost-watch"), "Run trial (none left today)");
  assert.strictEqual(b.getAttribute("aria-disabled"), "true");
  assert.strictEqual(b.getAttribute("title"), "No runs left today: the limit counts Run now and Run trial together");
  b.click();
  await tick();
  assert.deepStrictEqual(t.box.asked, []);
  assert.deepStrictEqual(t.box.posts, []);
});

test("Approve opens what the trial did (the run detail), then posts exactly the run and hash the server gave", async () => {
  // The card's last_trial is not what Approve posts: approve_run is (the server's Approvable said this one may be approved).
  const other = Object.assign({}, RUN, { id: "1111111111111111" });
  const waiting = card({ state: "waiting_approval", state_text: "Your trial ran: look at what it did, then approve it", approve_run: "fedcba9876543210", needs_hash: "nh-1", last_trial: other, last_run: other });
  const t = await show({ appsList: list(waiting), postReply: { app: card({ state: "approved", approved: true, state_text: "Approved: it runs on its schedule, and Run now works" }) } });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  assert.ok(t.box.gets.some(([p]) => p === "/api/projects/infra-prod/apps/cost-watch/runs/fedcba9876543210"));
  assert.deepStrictEqual(t.box.posts, [], "opening shows the measurements; it approves nothing");
  const panel = byCls(cardOf(t, "cost-watch"), "pfapp-approve")[0];
  assert.deepStrictEqual(texts(panel, "pfapp-measure"), [
    "Outcome: finished", "Websites reached: api.anthropic.com (2)", "AWS credentials minted: prod (2)", "Paid API: $0.06 charged", "Agent: $0.42 of its $1.00 budget",
  ]);
  btn(panel, "Approve this trial").click();
  await tick();
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/approve", "POST", "same-origin", "application/json", JSON.stringify({ run: "fedcba9876543210", needs_hash: "nh-1" })]]);
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "chip"), ["Approved"]);
  assert.strictEqual(byCls(c, "pfapp-approve").length, 0, "the panel closes once approved");
});

test("Approve this trial is off while its POST is out: a second click sends nothing", async () => {
  let release;
  const waiting = card({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "nh-1", last_trial: RUN });
  const t = await show({ appsList: list(waiting), postHold: new Promise((r) => { release = r; }), postReply: { app: card({ state: "approved", approved: true }) } });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  btn(cardOf(t, "cost-watch"), "Approve this trial").click();
  await tick();
  const again = btn(cardOf(t, "cost-watch"), "Approving…");
  assert.strictEqual(again.disabled, true);
  again.onclick();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  release();
  await tick();
});

test("Approve: a detail that cannot be read falls back to the card's own summary; Cancel closes the panel", async () => {
  const waiting = card({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "nh-1", last_trial: RUN });
  const t = await show({ appsList: list(waiting), detailFail: new Error("boom") });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  assert.deepStrictEqual(texts(byCls(cardOf(t, "cost-watch"), "pfapp-approve")[0], "pfapp-measure"), ["Outcome: finished", "Agent: $0.42"]);
  // No run detail page yet (F4): the panel says so instead of hiding it.
  assert.deepStrictEqual(texts(byCls(cardOf(t, "cost-watch"), "pfapp-approve")[0], "pfapp-nohook"), ["This needs a screen that is not built yet"]);
  assert.ok(t.box.warns.includes('apps: no "runDetail" hook is registered, so this fix has no button'));
  btn(cardOf(t, "cost-watch"), "Cancel").click();
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-approve").length, 0);
  assert.deepStrictEqual(t.box.posts, []);
});

test("Approve: F4's run detail is one click away when its hook is there", async () => {
  const waiting = card({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "nh-1", last_trial: RUN });
  const t = await show({ appsList: list(waiting) });
  const seen = [];
  t.run("pfappRegisterHook")("runDetail", (c, run) => seen.push([c.app, run]));
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-nohook"), []);
  btn(cardOf(t, "cost-watch"), "See the whole run").click();
  assert.deepStrictEqual(seen, [["cost-watch", "fedcba9876543210"]]);
});

// F4: a card that has run has a way to its run history once apprun.js has registered the runs hook; without the hook, no button.
test("Run history: one click from a card that has run, through F4's runs hook; none before a first run or without the hook", async () => {
  const ran = card({ state: "approved", approved: true, last_run: RUN });
  let t = await show({ appsList: list(ran, card({ app: "tag-audit" })) });
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Run history"), undefined, "no hook: no button");
  t = await show({ appsList: list(ran, card({ app: "tag-audit" })) });
  const seen = [];
  t.run("pfappRegisterHook")("runs", (c) => seen.push(c.app));
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(btn(cardOf(t, "tag-audit"), "Run history"), undefined, "never ran: nothing to list");
  const b = btn(cardOf(t, "cost-watch"), "Run history");
  assert.ok(b);
  assert.strictEqual(b.getAttribute("aria-label"), "Run history of cost-watch");
  b.click();
  assert.deepStrictEqual(seen, ["cost-watch"]);
  // A card whose only run so far is its trial has a history too.
  t = await show({ appsList: list(card({ state: "waiting_approval", last_trial: RUN })) });
  t.run("pfappRegisterHook")("runs", () => {});
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.ok(btn(cardOf(t, "cost-watch"), "Run history"));
});

// Spec 10.7 (controller ruling): a "Latest report" button, only when the server names a run with a report, through the report hook. The
// report is not drawn on the card.
test("Latest report: one click to the run that kept it, through apprun.js's report hook; none without a report run or without the hook", async () => {
  const withReport = card({ state: "approved", approved: true, last_run: RUN, report_run: "0123456789abcdef" });
  let t = await show({ appsList: list(withReport) });
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Latest report"), undefined, "no hook: no button");
  t = await show({ appsList: list(withReport, card({ app: "tag-audit", state: "approved", approved: true, last_run: RUN })) });
  const seen = [];
  t.run("pfappRegisterHook")("report", (c, run) => seen.push([c.app, c.project, run]));
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(btn(cardOf(t, "tag-audit"), "Latest report"), undefined, "ran, but kept no report: no button");
  const b = btn(cardOf(t, "cost-watch"), "Latest report");
  assert.ok(b);
  assert.strictEqual(b.getAttribute("aria-label"), "Latest report of cost-watch");
  b.click();
  assert.deepStrictEqual(seen, [["cost-watch", "infra-prod", "0123456789abcdef"]]);
  // Not drawn on the card: no report text, no markdown body inside it.
  assert.deepStrictEqual(byCls(cardOf(t, "cost-watch"), "md-body"), []);
  // The button is on the card's runs line, beside Run history, and not among the run buttons.
  assert.ok(!runBtns(cardOf(t, "cost-watch")).includes(b) || b.textContent === "Latest report");
});

test("Latest report is offered on a card that has a problem too: it is a read, not a run", async () => {
  const drift = card({ report_run: "0123456789abcdef", last_run: RUN, problems: [{ kind: "drifted", text: "This project changed", fix: "reconfirm" }] });
  const t = await show({ appsList: list(drift) });
  t.run("pfappRegisterHook")("report", () => {});
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.ok(btn(cardOf(t, "cost-watch"), "Latest report"));
  assert.strictEqual(runBtns(cardOf(t, "cost-watch")).filter((b) => /Run trial|Run now|Approve/.test(b.textContent)).length, 0);
});

test("Approve refused (a newer trial ran): the words show and the cards are read again", async () => {
  const waiting = card({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "nh-1", last_trial: RUN });
  const t = await show({ appsList: list(waiting), postFail: Object.assign(new Error("a newer trial of this app ran after that one: look at the newest trial, or run a new one"), { status: 409, code: "trial_outdated" }) });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  const before = t.box.gets.length;
  btn(cardOf(t, "cost-watch"), "Approve this trial").click();
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["a newer trial of this app ran after that one: look at the newest trial, or run a new one"]);
  assert.ok(t.box.gets.length > before);
});

// ---- the fixes ---------------------------------------------------------------------------------------------------------------------------

test("need_unmet add_host: Add to Websites opens Access with the host in a new row, and Save writes it with the project's rev", async () => {
  const c = card({ problems: [{ kind: "egress", text: "this project does not allow ce.us-east-1.amazonaws.com", fix: "add_host", source: "aws", host: "ce.us-east-1.amazonaws.com" }] });
  const t = await show({ appsList: list(c) });
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-problem")[0];
  assert.ok(line.textContent.startsWith("This project does not allow ce.us-east-1.amazonaws.com"));
  btn(line, "Add to Websites").click();
  await tick();
  assert.strictEqual(t.run("pfvState.openBlock"), "access");
  assert.deepStrictEqual(JSON.parse(t.run("JSON.stringify(pfcLive(pfvState.edits.access.values.domains).map((e) => e.host))")), ["ce.us-east-1.amazonaws.com"]);
  btn(block(t, "access"), "Save").click();
  await tick(6);
  assert.strictEqual(t.box.puts.length, 1);
  assert.strictEqual(t.box.puts[0].rev, "r1", "the save names the revision the page opened");
  assert.deepStrictEqual(t.box.puts[0].egress_allow, ["ce.us-east-1.amazonaws.com"]);
});

test("open_accounts opens Accounts; check_aws_config opens Credentials", async () => {
  const c = card({ problems: [
    { kind: "account", text: "this project's account has no token for unattended runs", fix: "open_accounts" },
    { kind: "account_unread", text: "Can't read the AWS account for prod; check the AWS config", fix: "check_aws_config", connection: "prod" },
  ] });
  const t = await show({ appsList: list(c) });
  btn(cardOf(t, "cost-watch"), "Open Accounts").click();
  await tick();
  btn(cardOf(t, "cost-watch"), "Open Credentials").click();
  await tick();
  assert.ok(t.calls.includes("openSettings:accounts"));
  assert.ok(t.calls.includes("openSettings:creds"));
});

test("add_connection opens the Access block's picker", async () => {
  const c = card({ problems: [{ kind: "connection", text: "the AWS connection prod is no longer in this project, and it has no other", fix: "add_connection", connection: "prod" }] });
  const t = await show({ appsList: list(c) });
  btn(cardOf(t, "cost-watch"), "Add AWS access").click();
  await tick();
  assert.strictEqual(t.run("pfvState.openBlock"), "access");
});

test("Choose a folder opens the Folder block", async () => {
  const c = card({ problems: [{ kind: "folder", text: "This project has no folder, so there are no past conversations to read. Choose a folder in the project's settings.", fix: "choose_folder" }] });
  const t = await show({ appsList: list(c) });
  btn(cardOf(t, "cost-watch"), "Choose a folder").click();
  await tick();
  assert.strictEqual(t.run("pfvState.openBlock"), "folder");
});

test("See: past conversations are a plain note, not a warning", async () => {
  const approval = { id: "a1", state: "approved", term: "until_stopped", ends: "", renew: false, approved_at: "2026-12-24T10:00:00+07:00", approved_where: "CuliBox",
    power_digest: "d1", targets: [], live_targets: [], hosts: [], paid: [], past_conversations: { source: "past", folder: "~/code/shop" } };
  const t = await show({ appsList: list(card({ state: "approved", state_text: "Approved", approved: true, approval })) });
  btn(byCls(cardOf(t, "cost-watch"), "pfapp-k-approval")[0], "See").click();
  const see = byCls(cardOf(t, "cost-watch"), "appsee")[0];
  assert.deepStrictEqual(texts(see, "appsee-head"), ["Past conversations"]);
  assert.strictEqual(byCls(see, "appsee-note")[0].classList.contains("pfapp-warn"), false);
  assert.strictEqual(byCls(see, "appsee-note")[0].classList.contains("muted"), true);
});

test("Add to Websites on a project from config.json: when the editor refuses, the card says why and points to Duplicate; nothing is saved", async () => {
  const c = card({ problems: [{ kind: "egress", text: "this project does not allow api.example.net", fix: "add_host", host: "api.example.net" }] });
  const t = await show({ appsList: list(c), profiles: [row({ editable: false, source: "config" })], pfvAllowHost: async () => "refused" });
  btn(cardOf(t, "cost-watch"), "Add to Websites").click();
  await tick();
  const why = "infra-prod is set in config.json: add api.example.net to its egress_allow there, or Duplicate it to change it.";
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), [why], "on the card, where a refusal's words go");
  assert.deepStrictEqual(t.box.toasts, [], "not a toast: the phone's editor covers it");
  assert.deepStrictEqual(t.box.puts, []);
});

test("Add to Websites on an editable project: the row opens and the card says nothing more; a refusal that is not a lock says nothing here", async () => {
  const c = card({ problems: [{ kind: "egress", text: "this project does not allow api.example.net", fix: "add_host", host: "api.example.net" }] });
  for (const said of ["added", "present", "refused", "unavailable"]) {
    const t = await show({ appsList: list(c), pfvAllowHost: async () => said });
    btn(cardOf(t, "cost-watch"), "Add to Websites").click();
    await tick();
    assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), [], said);
  }
});

test("phone: Add to Websites on a locked project says the same why", async () => {
  const c = card({ problems: [{ kind: "egress", text: "x", fix: "add_host", host: "api.example.net" }] });
  const t = page({ appsList: list(c), profiles: [row({ editable: false, source: "config" })], pfPhoneAllowHost: async () => "unavailable" }, { phone: true });
  await t.box.pfappReload("infra-prod");
  await tick();
  btn(t.els["pf-apps-list"], "Add to Websites").click();
  await tick();
  assert.deepStrictEqual(texts(byCls(t.els["pf-apps-list"], "pfapp-app")[0], "pfv-ferr"), ["infra-prod is set in config.json: add api.example.net to its egress_allow there, or Duplicate it to change it."]);
});

test("need_reconfirm: Review and confirm calls F3's confirm hook with the card; without the hook there is no button", async () => {
  const paused = card({ state: "paused", paused: "need_reconfirm", state_text: "Paused: confirm what this app asks for now",
    problems: [{ kind: "need_reconfirm", text: "Paused: confirm what this app asks for now", fix: "reconfirm" }] });
  const t = await show({ appsList: list(paused) });
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Review and confirm"), undefined);
  // A missing hook is never silent: the card says so, and the console says which hook, once.
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-nohook"), ["This needs a screen that is not built yet"]);
  t.run("pfappRepaint")();
  t.run("pfappRepaint")();
  assert.deepStrictEqual(t.box.warns.filter((w) => /hook/.test(w)), ['apps: no "confirm" hook is registered, so this fix has no button']);
  const seen = [];
  t.run("pfappRegisterHook")("confirm", (c, p) => seen.push([c.app, p.kind]));
  t.run("pfappRepaint")();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-nohook"), []);
  btn(cardOf(t, "cost-watch"), "Review and confirm").click();
  assert.deepStrictEqual(seen, [["cost-watch", "need_reconfirm"]]);
  // The pause words are the state line, said once.
  assert.strictEqual(cardOf(t, "cost-watch").textContent.split("Paused: confirm what this app asks for now").length, 2);
});

test("budget_ceiling: Raise asks, then posts the month and the server's raise_to_usd", async () => {
  const budget = { month: "2026-12", spent_usd: 5, ceiling_usd: 5, base_usd: 5, raise_to_usd: 12.5, raised: false, can_raise: true };
  const paused = card({ state: "paused", paused: "budget_ceiling", state_text: "Paused: this month's paid-API limit is reached", budget,
    problems: [{ kind: "budget_ceiling", text: "Paused: this month's paid-API limit is reached", fix: "raise_ceiling" }] });
  const t = await show({ appsList: list(paused), postReply: { app: card({ state: "approved", approved: true }) } });
  btn(cardOf(t, "cost-watch"), "Raise this month's limit to $12.50").click();
  await tick();
  assert.strictEqual(t.box.asked.length, 1);
  assert.strictEqual(t.box.asked[0].confirmLabel, "Raise to $12.50");
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/ceiling", "POST", "same-origin", "application/json", JSON.stringify({ month: "2026-12", usd: 12.5 })]]);
});

test("R16: Change time asks for HH:MM and posts it to …/schedule; Cancel posts nothing; the server's refusal shows on the card", async () => {
  const t = await show({ appsList: list(card()), postReply: { app: card({ schedule: Object.assign({}, card().schedule, { hhmm: "18:30" }) }) } });
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-time"), ["Runs at 07:00 host time (+07) Change time"]);
  t.box.prompted = [];
  t.box.askPrompt = async (q) => { t.box.prompted.push(q); return t.box.promptAnswer; };
  t.box.promptAnswer = null;
  btn(cardOf(t, "cost-watch"), "Change time").click();
  await tick();
  assert.deepStrictEqual(t.box.posts, []);
  assert.strictEqual(t.box.prompted[0].value, "07:00");
  assert.strictEqual(t.box.prompted[0].confirmLabel, "Save");
  t.box.promptAnswer = "18:30";
  btn(cardOf(t, "cost-watch"), "Change time").click();
  await tick();
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/schedule", "POST", "same-origin", "application/json", JSON.stringify({ hhmm: "18:30" })]]);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-time"), ["Runs at 18:30 host time (+07) Change time"]);
  t.box.postFail = Object.assign(new Error("the time must be HH:MM, 00:00 to 23:59"), { status: 422, code: "bad_time" });
  t.box.promptAnswer = "25:00";
  btn(cardOf(t, "cost-watch"), "Change time").click();
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["the time must be HH:MM, 00:00 to 23:59"]);
});

test("migration_failed: one line that says the next release fixes it, no button", async () => {
  const paused = card({ state: "paused", paused: "migration_failed", state_text: "Paused: its data could not be moved to the new version; it runs again with the next version",
    problems: [{ kind: "migration_failed", text: "Paused: its data could not be moved to the new version; it runs again with the next version" }] });
  const t = await show({ appsList: list(paused) });
  const c = cardOf(t, "cost-watch");
  // The fallback pause words already say the next version fixes it: no second line saying the same.
  assert.deepStrictEqual(texts(c, "pfapp-note"), []);
  assert.deepStrictEqual(runBtns(c).concat(buttons(c).filter((b) => b.textContent === "Change time")).map((b) => b.textContent), ["Change time"], "no fix button: only the run time's own control");
  const real = await show({ appsList: list(card({ state: "paused", paused: "migration_failed", state_text: "Paused: the state migration to v1.1.0 failed: the step exited with code 1",
    problems: [{ kind: "migration_failed", text: "Paused: the state migration to v1.1.0 failed: the step exited with code 1" }] })) });
  assert.deepStrictEqual(texts(cardOf(real, "cost-watch"), "pfapp-note"), ["Fixed in the next CuliBox release"]);
});

test("app_missing and project_missing: words only", async () => {
  const gone = card({ in_catalog: false, problems: [{ kind: "app_missing", text: "This CuliBox no longer has this app, so it does not run; delete it to remove its data" }] });
  const orphan = card({ app: "tag-audit", state: "project_missing", state_text: "The project of this app no longer exists, so it does not run; delete the app to remove its data" });
  const t = await show({ appsList: list(gone, orphan) });
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-problem"), ["This CuliBox no longer has this app, so it does not run; delete it to remove its data"]);
  assert.deepStrictEqual(buttons(cardOf(t, "tag-audit")), []);
  assert.deepStrictEqual(texts(cardOf(t, "tag-audit"), "chip"), ["Project deleted"]);
});

test("sign-in: 'Sign in before …' with Sign in, which starts the existing SSO sign-in; when it ends the cards are read again", async () => {
  const sign = { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "corp-sso", slot: "2026-12-21T07:00:00+07:00", until: "2099-12-18T20:00:00+07:00", connections: ["prod"] };
  const t = await show({ appsList: list(card({ state: "approved", approved: true, sign_in: sign })) });
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-signin")[0];
  assert.ok(line.textContent.startsWith("Sign in before Monday 07:00"));
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-until"), ["Your sign-in ends Fri 18 Dec 20:00"]);
  btn(line, "Sign in").click();
  await tick();
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"]);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "sso-flow"), ["corp-sso:pending"]);
  assert.strictEqual(t.box.ssoWatch.profile, "corp-sso");
  assert.strictEqual(t.box.ssoWatch.hooks.alive(), true);
  const before = t.box.gets.length;
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.ok(t.box.gets.length > before, "read again: the problem clears by itself");
  // The real flow helpers are credentials.js's, by these names.
  for (const n of ["ssoSourceStart", "ssoSourceWatch", "ssoFlowNodes", "awsErrText"]) assert.ok(credFn(n));
});

test("F5: an approved card says 'Box VM is off: scheduled runs are skipped'", async () => {
  const t = await show({ appsList: { apps: [card({ state: "approved", approved: true })], vm_off_by_hand: true, vm_off_text: "Box VM is off: scheduled runs are skipped" } });
  assert.ok(texts(cardOf(t, "cost-watch"), "pfapp-warn").includes("Box VM is off: scheduled runs are skipped"));
});

test("the last result and open findings are on the card", async () => {
  const t = await show({ appsList: list(card({ last_run: { id: "a", trigger: "schedule", state: "skipped", class: "skipped_vm_off", created: "2026-12-14T07:00:00+07:00" }, open_findings: 2, findings_run: "b" })) });
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-line"), ["Last run, Mon 14 Dec 07:00: skipped, the box VM was off", "2 open findings"]);
});

test("hostile text from the server is drawn as text", async () => {
  const t = await show({ appsList: list(card({ app: "x<img src=x onerror=1>", state_text: "<b>bold</b>" })) });
  const c = byCls(apps(t), "pfapp-app")[0];
  assert.deepStrictEqual(texts(c, "pfapp-name"), ["x<img src=x onerror=1>"]);
  assert.strictEqual(c.all((n) => n.tag === "img" || n.tag === "b").length, 0);
});

// ---- the approval: what it may read and until when, its end and its renewal ----------------------------------------------------------------

const APPROVAL = (over) => Object.assign({
  id: "ap1", state: "approved", term: "90d", ends: "2099-03-24T07:00:00+07:00", renew: false, approved_at: "2026-12-24T07:00:00+07:00", approved_where: "CuliBox", power_digest: "pd-1",
  targets: [{ provider: "aws", connection: "sandbox", account: "123456789012", identity: "arn:aws:iam::123456789012:role/reader", narrowed_by: "per_task", actions: ["ce:GetCostAndUsage", "ce:GetTags"] }],
  hosts: ["ce.us-east-1.amazonaws.com"], paid: [{ name: "Cost Explorer", usd_per_request: 0.01, per_run_requests: 50, per_month_usd: 5 }],
}, over);
const dated = (over, ap) => card(Object.assign({ state: "approved", approved: true, needs_hash: "nh-1", approval: APPROVAL(ap) }, over));
const answer = (status, code, msg, more) => Object.assign(new Error(msg), { status, code, body: Object.assign({ code, error: msg }, more) });
const SIGNIN = answer(409, "sign_in_needed", 'sign in to AWS for "sandbox": this app cannot run without it', { source_profile: "corp-sso", connections: ["sandbox"] });

test("who the app signs in as is text, whatever it says", async () => {
  const bad = "<img src=x onerror=1>";
  const targets = [{ provider: "aws", connection: "sandbox", account: "123456789012", identity: bad, narrowed_by: "per_task", actions: ["ce:GetTags"] }];
  const signing = [{ connection: "sandbox", approved: true, was: { account: "1", identity: bad, narrowed_by: "per_task" }, now: { account: "1", identity: "", narrowed_by: "per_task" } }];
  const t = await show({ appsList: list(dated({ signing }, { targets })) });
  btn(byCls(cardOf(t, "cost-watch"), "pfapp-k-approval")[0], "See").click();
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "appsee-signs"), ["Signs in as " + bad]);
  assert.deepStrictEqual(texts(c, "pfapp-k-signing"), ["It signed in as " + bad + " when you approved it, and signs in as someone CuliBox cannot read now."]);
  assert.strictEqual(c.all((n) => n.tag === "img").length, 0);
});

test("the card says what the app may read and until when; See opens the list in place, and Hide closes it", async () => {
  const t = await show({ appsList: list(dated()) });
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-k-approval")[0];
  assert.ok(line.textContent.startsWith('May read 2 things in account "sandbox", until 24 Mar 2099'));
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "appsee").length, 0);
  assert.strictEqual(btn(line, "See").getAttribute("aria-expanded"), "false");
  btn(line, "See").click();
  const see = byCls(cardOf(t, "cost-watch"), "appsee")[0];
  assert.deepStrictEqual(texts(see, "appsee-head"), ['Account "sandbox" (123456789012)', "Websites", "Paid APIs"]);
  assert.deepStrictEqual(see.all((n) => n.tag === "li").map((n) => n.textContent),
    ["ce:GetCostAndUsage", "ce:GetTags", "ce.us-east-1.amazonaws.com", "Cost Explorer: $0.01 a request, up to 50 requests a run, at most $5.00 a month"]);
  assert.deepStrictEqual(texts(see, "appsee-signs"), ["Signs in as the role readerarn:aws:iam::123456789012:role/reader"]);
  assert.deepStrictEqual(texts(see, "appsigns-full"), ["arn:aws:iam::123456789012:role/reader"]);
  assert.deepStrictEqual(texts(see, "appsee-note"), ["Limited to these reads"]);
  assert.deepStrictEqual(texts(see, "appsee-when"), ["Approved 24 Dec 2026 in CuliBox"]);
  // It stays open over a read of the cards.
  await t.box.pfappReload("infra-prod");
  await tick();
  const hide = btn(cardOf(t, "cost-watch"), "Hide");
  assert.strictEqual(hide.getAttribute("aria-expanded"), "true");
  hide.click();
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "appsee").length, 0);
});

test("an ended card says so once, with Renew through the renew hook, and has no run button", async () => {
  const t = await show({ appsList: list(dated({ state: "ended", state_text: "server words", approved: false }, { state: "ended", ends: "2026-12-20T07:00:00+07:00", renew: true })) });
  const seen = [];
  t.run("pfappRegisterHook")("renew", (c) => seen.push(c.app));
  t.run("pfappRepaint")();
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "chip"), ["Ended"]);
  assert.deepStrictEqual(texts(c, "pfapp-state"), []);
  assert.ok(byCls(c, "pfapp-k-ended")[0].textContent.startsWith("The approval ended on 20 Dec 2026, so it does not run."));
  assert.deepStrictEqual(runBtns(c).map((b) => b.textContent), ["Renew", "Stop"]);
  btn(c, "Renew").click();
  assert.deepStrictEqual(seen, ["cost-watch"]);
});

test("a run missed for the sign-in: Run now stands on that line, once", async () => {
  const t = await show({ appsList: list(dated({ missed: { slot: "2026-12-21T07:00:00+07:00", connection: "sandbox" } })), postReply: { app: dated() } });
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(buttons(c).filter((b) => /^Run now/.test(b.textContent)).length, 1);
  btn(byCls(c, "pfapp-k-missed")[0], "Run now (3 left today)").click();
  await tick();
  assert.deepStrictEqual(t.box.posts.map((p) => p.path), ["/api/projects/infra-prod/apps/cost-watch/run"]);
});

test("Stop asks in its words, says Stopping, and a warning of the answer stays on the card in its words", async () => {
  let release;
  const t = await show({ appsList: list(dated()), postHold: new Promise((r) => { release = r; }), postReply: { app: card({ state: "off", enabled: false }), warning: "The app is off. CuliBox could not write this to the audit log: check the disk." } });
  btn(cardOf(t, "cost-watch"), "Stop").click();
  await tick();
  assert.strictEqual(t.box.asked[0].title, "Stop cost-watch?");
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Stopping…").disabled, true);
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Stopping…").getAttribute("aria-label"), "Stopping… cost-watch", "what is read out follows the words on the button");
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Stopping…").getAttribute("aria-busy"), "true");
  release();
  await tick();
  const w = byCls(cardOf(t, "cost-watch"), "pfapp-warned")[0];
  assert.strictEqual(w.textContent, "The app is off. CuliBox could not write this to the audit log: check the disk.");
  assert.strictEqual(w.getAttribute("role"), "alert");
});

test("Approve posts the digest it was opened with; refused because it changed: the panel closes, the words stay and the cards are read again", async () => {
  const waiting = dated({ state: "waiting_approval", approved: false, approve_run: RUN.id, last_trial: RUN }, { state: "trial", ends: "" });
  const t = await show({ appsList: list(waiting), postFail: answer(409, "needs_changed", "What this app needs changed since you looked: look again, then approve") });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  const before = t.box.gets.length;
  btn(cardOf(t, "cost-watch"), "Approve this trial").click();
  await tick();
  assert.deepStrictEqual(JSON.parse(t.box.posts[0].opt.body), { run: RUN.id, needs_hash: "nh-1", power_digest: "pd-1" });
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-approve").length, 0);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["What this app needs changed since you looked: look again, then approve"]);
  assert.ok(t.box.gets.length > before);
});

// ---- a run that waits for a sign-in ---------------------------------------------------------------------------------------------------------

const waiting = async (o) => {
  const t = await show({ appsList: list(dated()), postFail: SIGNIN }, o);
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  return t;
};

test("Run now while signed out: the sign-in opens in the card, and the run starts by itself, once, when it is done", async () => {
  const t = await waiting();
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"]);
  const box = byCls(cardOf(t, "cost-watch"), "pfapp-wait-in")[0];
  assert.ok(box.textContent.includes("The run starts by itself when the sign-in is done."));
  assert.deepStrictEqual(texts(box, "sso-flow"), ["corp-sso:pending"]);
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Run now (3 left today)"), undefined, "not offered twice while it waits");
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), [], "it waits, it is not refused");
  // The sign-in is in a tab of its own, so this one is hidden when it ends.
  t.box.document.hidden = true;
  t.box.postFail = null;
  t.box.postReply = { app: dated({ state: "running", running: Object.assign({}, RUN, { state: "running" }) }) };
  t.box.ssoWatch.hooks.onEnd("ok");
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 2, "one press, one run after the sign-in");
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in").length, 0);
});

test("Cancel ends the wait: the sign-in done later starts nothing, and the run button is back", async () => {
  const t = await waiting();
  btn(cardOf(t, "cost-watch"), "Cancel").click();
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in").length, 0);
  assert.ok(btn(cardOf(t, "cost-watch"), "Run now (3 left today)"));
  assert.strictEqual(t.box.ssoWatch.hooks.alive(), false);
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
});

test("the project left while it waits: the sign-in done later starts nothing, there or here", async () => {
  const t = await waiting();
  const hooks = t.box.ssoWatch.hooks;
  t.run("pfappReset")("infra-b");
  t.run("pfappReset")("infra-prod");
  await t.box.pfappReload("infra-prod");
  hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
});

test("a host that asks for the very same sign-in again: the page asks for a press, it does not go round", async () => {
  const t = await waiting();
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 2);
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"], "not started again by itself");
  assert.ok(btn(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in")[0], "Sign in"));
});

test("turned on, and its trial waits for a sign-in, or did not start: the card says which", async () => {
  const t = await show({ appsList: list(dated({ state: "trial", approved: false }, { state: "trial", ends: "" })) });
  const st = { project: "infra-prod", app: "cost-watch" };
  await t.run("pfappTurnedOn")(st, { trial: { started: false, code: "sign_in_needed", error: "sign in first", source_profile: "corp-sso", connections: ["sandbox"] } });
  await tick();
  assert.ok(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in")[0].textContent.includes("The trial starts by itself when the sign-in is done."));
  await t.run("pfappTurnedOn")(st, { trial: { started: false, code: "busy", error: "this app is running now" } });
  await tick();
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in").length, 0);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["This app is running now"]);
});

test("the sign-in is asked every 2 s: with nothing new the card is not drawn again, so the link, a selected code and the keyboard stay", async () => {
  const t = await waiting();
  const link = byCls(cardOf(t, "cost-watch"), "lnk")[0];
  link.focus();
  t.box.ssoWatch.hooks.onState({ st: { state: "pending", uri: "https://device.sso.example.com", code: "ABCD-EFGH" } });
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "lnk")[0], link, "the very same link");
  // Something new: drawn again, and the keyboard is on the new link.
  t.box.ssoWatch.hooks.onState({ st: { state: "pending", uri: "https://device.sso.example.com", code: "WXYZ-EFGH" } });
  const now = byCls(cardOf(t, "cost-watch"), "lnk")[0];
  assert.notStrictEqual(now, link);
  assert.strictEqual(t.box.document.activeElement, now);
});

test("the keyboard stays on the button it was on, whatever draws the cards again", async () => {
  const t = await show({ appsList: list(dated(), dated({ app: "tag-audit" })) });
  t.run("pfappRegisterHook")("runs", () => {});
  t.run("pfappRegisterHook")("delete", () => {});
  t.box.appsList = list(dated({ last_run: RUN }), dated({ app: "tag-audit", last_run: RUN }));
  await t.box.pfappReload("infra-prod");
  for (const label of ["Run history", "See", "Change time", "Run now (3 left today)", "Stop", "Delete…"]) {
    const b = btn(cardOf(t, "tag-audit"), label);
    b.focus();
    t.run("pfappRepaint")();
    const again = btn(cardOf(t, "tag-audit"), label);
    assert.notStrictEqual(again, b);
    assert.strictEqual(t.box.document.activeElement, again, label);
  }
  // Nothing of the cards had the keyboard: they do not take it.
  t.els["pf-navlist"].setAttribute("tabindex", "0");
  t.els["pf-navlist"].focus();
  t.run("pfappRepaint")();
  assert.strictEqual(t.box.document.activeElement, t.els["pf-navlist"]);
});

test("a pressed button is off while its POST is out, and has the keyboard again when it is back", async () => {
  let release;
  const t = await show({ appsList: list(dated()), postHold: new Promise((r) => { release = r; }), postReply: { app: dated({ run_now_left: 2 }) } });
  const b = btn(cardOf(t, "cost-watch"), "Run now (3 left today)");
  b.focus();
  b.click();
  await tick();
  release();
  await tick();
  assert.strictEqual(t.box.document.activeElement, btn(cardOf(t, "cost-watch"), "Run now (2 left today)"));
});

test("after a Stop the keyboard is not on Turn on", async () => {
  let release;
  const t = await show({ appsList: list(dated()), postHold: new Promise((r) => { release = r; }), postReply: { app: card({ state: "off", enabled: false }) } });
  t.run("pfappRegisterHook")("enable", () => {});
  const b = btn(cardOf(t, "cost-watch"), "Stop");
  b.focus();
  b.click();
  await tick();
  release();
  await tick();
  assert.ok(btn(cardOf(t, "cost-watch"), "Turn on"));
  assert.notStrictEqual(t.box.document.activeElement, btn(cardOf(t, "cost-watch"), "Turn on"));
});

test("two apps wait for one sign-in: Cancel on one keeps it for the other, and each starts once when it is done", async () => {
  const two = list(dated(), dated({ app: "tag-audit" }));
  const t = await show({ appsList: two, postFail: SIGNIN });
  for (const app of ["cost-watch", "tag-audit"]) { btn(cardOf(t, app), "Run now (3 left today)").click(); await tick(); }
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"], "one sign-in");
  btn(cardOf(t, "cost-watch"), "Cancel").click();
  assert.strictEqual(t.box.ssoWatch.hooks.alive(), true);
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  t.box.postFail = null;
  t.box.postReply = {};
  const before = t.box.posts.length;
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.deepStrictEqual(t.box.posts.slice(before).map((p) => p.path).sort(), ["cost-watch", "tag-audit"].map((a) => "/api/projects/infra-prod/apps/" + a + "/run"));
});

test("the sign-in ends while another page of CuliBox is shown: nothing starts, and the card says what to press", async () => {
  const t = await waiting();
  t.els["settings-modal"].classList.remove("as-page");
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  t.els["settings-modal"].classList.add("as-page");
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["The run did not start: press Run now."]);
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in").length, 0);
});

test("a run refused for a sign-in after the project was left and opened again: its words are said, and no sign-in opens by itself", async () => {
  let refuse;
  const t = await show({ appsList: list(dated()) });
  const api = t.box.api;
  t.box.api = (p, opt) => (/\/run$/.test(p) ? new Promise((_, rej) => { refuse = rej; }) : api(p, opt));
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  t.run("pfappReset")("infra-b");
  t.run("pfappReset")("infra-prod");
  await t.box.pfappReload("infra-prod");
  refuse(SIGNIN);
  await tick();
  assert.deepStrictEqual(t.box.ssoStarts, []);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ['sign in to AWS for "sandbox": this app cannot run without it']);
});

test("turned on, and the answer comes after the person moved to another project: that one keeps its cards, and no sign-in opens", async () => {
  const t = await show({ appsList: list(dated()) });
  const reads = t.box.gets.length;
  await t.run("pfappTurnedOn")({ project: "infra-b", app: "cost-watch" }, { trial: { started: false, code: "sign_in_needed", error: "sign in first", source_profile: "corp-sso", connections: ["sandbox"] } });
  await tick();
  assert.strictEqual(t.box.gets.length, reads, "nothing is read for the project that was left");
  assert.ok(cardOf(t, "cost-watch"), "the block is still there");
  assert.deepStrictEqual(t.box.ssoStarts, []);
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-wait-in").length, 0);
});

test("turned on, and the project's page is closed when the answer comes: its card says what did not start once it is shown again", async () => {
  const t = await show({ appsList: list(dated({ state: "trial", approved: false }, { state: "trial", ends: "" })) });
  t.els["settings-modal"].classList.remove("as-page");
  await t.run("pfappTurnedOn")({ project: "infra-prod", app: "cost-watch" }, { trial: { started: false, code: "sign_in_needed", error: "sign in first", source_profile: "corp-sso", connections: ["sandbox"] } });
  await tick();
  assert.deepStrictEqual(t.box.ssoStarts, []);
  t.els["settings-modal"].classList.add("as-page");
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["The trial did not start: press Run trial."]);
});

test("phone: a run that waits for a sign-in shows it in the card, and starts when it is done", async () => {
  const t = page({ appsList: list(dated()), selectedProfile: "infra-prod", postFail: SIGNIN }, { phone: true });
  await t.box.pfappReload("infra-prod");
  await tick();
  const host = t.els["pf-apps-list"];
  btn(host, "Run now (3 left today)").click();
  await tick();
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"]);
  assert.ok(byCls(host, "pfapp-wait-in")[0].textContent.includes("The run starts by itself when the sign-in is done."));
  t.box.postFail = null;
  t.box.postReply = {};
  t.box.ssoWatch.hooks.onEnd("ok");
  await tick();
  assert.strictEqual(t.box.posts.length, 2);
  assert.strictEqual(byCls(host, "pfapp-wait-in").length, 0);
});

test("the Approve panel: See opens what this approval allows, in place; closed at first", async () => {
  const w = dated({ state: "waiting_approval", approved: false, approve_run: RUN.id, last_trial: RUN }, { state: "trial", ends: "", approved_at: "", approved_where: "" });
  const t = await show({ appsList: list(w) });
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  const panel = () => byCls(cardOf(t, "cost-watch"), "pfapp-approve")[0];
  assert.strictEqual(byCls(panel(), "appsee").length, 0);
  const see = btn(panel(), "See");
  assert.strictEqual(see.getAttribute("aria-label"), "See what this approval lets cost-watch do");
  assert.strictEqual(see.getAttribute("aria-expanded"), "false");
  see.focus();
  see.click();
  assert.deepStrictEqual(texts(panel(), "appsee-head"), ['Account "sandbox" (123456789012)', "Websites", "Paid APIs"]);
  assert.deepStrictEqual(texts(panel(), "appsee-signs"), ["Signs in as the role readerarn:aws:iam::123456789012:role/reader"]);
  assert.deepStrictEqual(texts(panel(), "appsee-note"), ["Limited to these reads"]);
  assert.deepStrictEqual(texts(panel(), "appsee-when"), []);
  const hide = btn(panel(), "Hide");
  assert.strictEqual(t.box.document.activeElement, hide);
  hide.click();
  assert.strictEqual(byCls(panel(), "appsee").length, 0);
  // Opened again on the card, it is closed again.
  btn(panel(), "See").click();
  btn(panel(), "Cancel").click();
  btn(cardOf(t, "cost-watch"), "Approve").click();
  await tick();
  assert.strictEqual(byCls(panel(), "appsee").length, 0);
});

// ---- running without a sign-in, and a limit AWS no longer gives ------------------------------------------------------------------------------

const MISSED = (over) => dated(Object.assign({ missed: { slot: "2026-12-21T07:00:00+07:00", connection: "sandbox" } }, over));
const VIEW = (over) => Object.assign({ connection: "sandbox", enabled: true, right_kind: true, phase: "off", apps: [], next: "" }, over);
const asksOf = (t) => t.box.gets.filter(([p]) => p.startsWith("/api/unattended/")).map(([p]) => p);

test("a missed run offers to run without a sign-in, beside Run now; how the connection stands is read once", async () => {
  const t = await show({ appsList: list(MISSED(), MISSED({ app: "tag-audit" })), unattended: { sandbox: VIEW() } });
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-k-missed")[0];
  assert.deepStrictEqual(buttons(line).map((b) => b.textContent), ["Run now (3 left today)", "Let it run without me"]);
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.deepStrictEqual(asksOf(t), ["/api/unattended/sandbox"], "two cards and two reads of the list, one question");
  const opened = [];
  t.box.unattOpen = (c) => opened.push(c);
  t.run("unattOpen = globalThis.unattOpen");
  btn(cardOf(t, "cost-watch"), "Let it run without me").click();
  assert.deepStrictEqual(opened, ["sandbox"]);
});

test("another kind of connection says what it needs; with the setting off, or a server without it, the card says nothing", async () => {
  let t = await show({ appsList: list(MISSED()), unattended: { sandbox: VIEW({ right_kind: false }) } });
  assert.ok(texts(cardOf(t, "cost-watch"), "pfapp-note").includes("This needs a connection that uses an agent role."));
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Let it run without me"), undefined);
  for (const unattended of [{ sandbox: VIEW({ enabled: false }) }, {}]) {
    t = await show({ appsList: list(MISSED()), unattended });
    assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-note"), []);
    assert.strictEqual(btn(cardOf(t, "cost-watch"), "Let it run without me"), undefined);
  }
  t = await show({ appsList: list(dated()), unattended: { sandbox: VIEW() } });
  assert.deepStrictEqual(asksOf(t), [], "nothing was missed: nothing is asked");
});

const LOST = { kind: "narrowing_lost", text: "AWS no longer lets CuliBox limit the connection sandbox to this app's reads, so it got no access", fix: "accept-not-narrowed", connection: "sandbox", request_id: "0123456789abcdef", power_digest: "pd-wide" };

test("a lost limit: the press asks once more, then posts the request, the hash and the power of the problem; Cancel posts nothing", async () => {
  let release;
  const t = await show({ appsList: list(dated({ problems: [LOST] })), answer: false, postHold: new Promise((r) => { release = r; }), postReply: { app: dated() } });
  btn(cardOf(t, "cost-watch"), "Allow it without the limit").click();
  await tick();
  assert.strictEqual(t.box.asked[0].title, "Allow cost-watch without the limit?");
  assert.deepStrictEqual(t.box.posts, []);
  t.box.answer = true;
  btn(cardOf(t, "cost-watch"), "Allow it without the limit").click();
  await tick();
  const b = btn(cardOf(t, "cost-watch"), "Allowing…");
  assert.deepStrictEqual([b.disabled, b.getAttribute("aria-busy")], [true, "true"]);
  release();
  await tick();
  assert.deepStrictEqual(postsOf(t).map((p) => [p[0], JSON.parse(p[4])]), [["/api/projects/infra-prod/apps/cost-watch/accept-not-narrowed", { request_id: "0123456789abcdef", needs_hash: "nh-1", power_digest: "pd-wide" }]]);
  assert.ok(btn(cardOf(t, "cost-watch"), "Run now (3 left today)"), "the card it got back runs again");
});

test("a lost limit that cannot be accepted now has the server's words and no press", async () => {
  const t = await show({ appsList: list(dated({ problems: [Object.assign({}, LOST, { fix: undefined, power_digest: undefined })] })) });
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-problem"), [LOST.text]);
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Allow it without the limit"), undefined);
});

// ---- refresh -----------------------------------------------------------------------------------------------------------------------------

test("a running card is read again until it ends; another project on screen stops the reads", async () => {
  const running = card({ state: "running", state_text: "Running now", running: Object.assign({}, RUN, { state: "running" }) });
  const t = await show({ appsList: list(running) });
  assert.strictEqual(t.box.timers.length, 1, "a read is planned");
  t.box.appsList = list(card({ state: "approved", approved: true, last_run: RUN }));
  const before = t.box.gets.length;
  t.box.fire();
  await tick();
  assert.ok(t.box.gets.length > before);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "chip"), ["Approved"]);
  assert.strictEqual(t.box.timers.length, 0, "nothing running: no more reads");
  // A planned read for a project that is no longer shown asks nothing.
  t.box.appsList = list(running);
  await t.box.pfappReload("infra-prod");
  t.run("pfvState").name = "other";
  const n = t.box.gets.length;
  t.box.fire();
  await tick();
  assert.strictEqual(t.box.gets.length, n);
});

test("switching project with a read planned: the new project's running card is read again (the old plan goes)", async () => {
  const running = (project) => card({ project, state: "running", state_text: "Running now", running: Object.assign({}, RUN, { state: "running" }) });
  const t = await show({ appsList: list(running("infra-prod")) });
  assert.strictEqual(t.box.timers.length, 1);
  t.box.appsList = list(running("infra-b"));
  t.run("pfvState").name = "infra-b";
  await t.box.pfappReload("infra-b");
  await tick();
  assert.strictEqual(t.box.timers.length, 1, "one read planned, for infra-b");
  const reads = () => t.box.gets.filter(([p]) => p === "/api/projects/infra-b/apps").length;
  const before = reads();
  t.box.fire();
  await tick();
  assert.strictEqual(reads(), before + 1, "infra-b was read again");
});

test("a hidden tab is not polled; the read comes back when the tab is shown again", async () => {
  const running = card({ state: "running", state_text: "Running now", running: Object.assign({}, RUN, { state: "running" }) });
  const t = await show({ appsList: list(running) });
  const doc = t.box.document;
  doc.hidden = true;
  const n = t.box.gets.length;
  t.box.fire();
  await tick();
  assert.strictEqual(t.box.gets.length, n, "nothing read while hidden");
  assert.strictEqual(t.box.timers.length, 0, "and nothing planned");
  doc.hidden = false;
  for (const f of doc.listeners.visibilitychange || []) f();
  await tick();
  assert.ok(t.box.gets.length > n, "read on showing the tab");
  assert.strictEqual(t.box.timers.length, 1, "and the poll is back while it runs");
});

test("after Run now the cards are read again for a while even before the run shows", async () => {
  const t = await show({ appsList: list(card({ state: "approved", approved: true })), postReply: { app: card({ state: "approved", approved: true, run_now_left: 2 }) } });
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  assert.ok(t.box.timers.length >= 1, "a read is planned so the run shows when it starts");
});

// ---- the phone and the Library ---------------------------------------------------------------------------------------------------------

test("phone: the editor's Apps block is painted and shown; the sign-in opens in the card; Add to Websites uses the phone's editor", async () => {
  const sign = { text: "Sign in before Monday 07:00", fix: "sso_login", source_profile: "corp-sso", until: "", connections: ["prod"] };
  const c = card({ sign_in: sign, problems: [{ kind: "egress", text: "x", fix: "add_host", host: "ce.us-east-1.amazonaws.com" }] });
  const t = page({ appsList: list(c) }, { phone: true });
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(t.els["pf-apps-block"].hidden, false);
  const host = t.els["pf-apps-list"];
  assert.deepStrictEqual(byCls(host, "pfapp-app").map((n) => n.dataset.app), ["cost-watch"]);
  btn(host, "Sign in").click();
  await tick();
  assert.deepStrictEqual(t.box.ssoStarts, ["corp-sso"]);
  assert.deepStrictEqual(texts(host, "sso-flow"), ["corp-sso:pending"], "its link and code are in the card");
  assert.ok(byCls(host, "pfapp-signin")[0].textContent.startsWith("Sign in before Monday 07:00"));
  btn(host, "Add to Websites").click();
  await tick();
  assert.ok(t.calls.includes("pfPhoneAllowHost:infra-prod:ce.us-east-1.amazonaws.com"));
  // Nothing to show: the phone block hides again.
  t.box.appsList = list();
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(t.els["pf-apps-block"].hidden, true);
});

test("the Library's app row opens the Apps block of the project it is on (desktop), or the phone editor", async () => {
  const t = await show({ appsList: list(card()) });
  Node.scrolled = [];
  await t.box.pfappOpenFromLibrary({ kind: "app", name: "cost-watch", on_in: ["infra-prod"] });
  await tick();
  assert.ok(t.calls.includes("openSettings:manage"));
  assert.ok(Node.scrolled.some(([n]) => n.id === "pfv-apps-host"), "scrolled to the Apps block");
  const p = page({ appsList: list(card()) }, { phone: true });
  await p.box.pfappOpenFromLibrary({ kind: "app", name: "cost-watch", on_in: ["infra-prod"] });
  await tick();
  assert.ok(p.calls.includes("editProfile:infra-prod"));
  // Not on anywhere: Settings › Projects, for the person to pick one.
  const q = page({}, { phone: true });
  await q.box.pfappOpenFromLibrary({ kind: "app", name: "cost-watch", on_in: [] });
  assert.ok(q.calls.includes("openSettings:manage"));
});

// F5: Delete is the card's quiet last line, through F5's delete hook (pfv-appsdelete.js); without the hook, no button. It is never in the
// actions row that holds Run trial, Approve or Run now, so a hurried click on a run button cannot land on it.
test("Delete…: a quiet button of its own on every card, apart from the run buttons, through F5's delete hook; none without the hook", async () => {
  const cards = [card(), card({ app: "a-approved", state: "approved", approved: true }), card({ app: "a-running", state: "running" }), card({ app: "an-off", state: "off", enabled: false }),
    card({ app: "a-missing", state: "project_missing" })];
  let t = await show({ appsList: list(...cards) });
  for (const c of cards) assert.strictEqual(btn(cardOf(t, c.app), "Delete…"), undefined, "no hook: no button");
  t = await show({ appsList: list(...cards) });
  const seen = [];
  t.run("pfappRegisterHook")("delete", (c) => seen.push([c.app, c.project]));
  await t.box.pfappReload("infra-prod");
  await tick();
  for (const c of cards) {
    const el = cardOf(t, c.app);
    const b = btn(el, "Delete…");
    assert.ok(b, c.app + " has Delete…");
    assert.strictEqual(b.getAttribute("aria-label"), "Delete " + c.app);
    assert.strictEqual(b.type, "button");
    // Not in the run buttons' row, nor on the line of any other control.
    for (const acts of byCls(el, "pfapp-acts")) assert.ok(!acts.contains(b), "not in the actions row");
    assert.ok(byCls(el, "pfapp-del")[0].contains(b), "on its own line");
    assert.deepStrictEqual(byCls(el, "pfapp-del")[0].children.length, 1, "alone on it");
    assert.ok(!/delete/i.test(runBtns(el).filter((x) => x !== b).map((x) => x.textContent).join(" ")), "no other button says delete");
  }
  // (A running card's Delete is drawn off: see "Delete is off while a run is running" below.)
  btn(cardOf(t, "a-approved"), "Delete…").click();
  assert.deepStrictEqual(seen, [["a-approved", "infra-prod"]], "the hook gets the card");
});

test("Delete…: it is the last thing on the card, after the run button and a refusal's words, and a busy card does not open it", async () => {
  const t = await show({ appsList: list(card({ state: "approved", approved: true })) });
  const seen = [];
  t.run("pfappRegisterHook")("delete", (c) => seen.push(c.app));
  t.box.postFail = Object.assign(new Error("the app is running"), { status: 409 });
  await t.box.pfappReload("infra-prod");
  await tick();
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  const el = cardOf(t, "cost-watch");
  const kids = el.children;
  assert.ok(byCls(el, "pfv-ferr").length === 1);
  assert.strictEqual(kids[kids.length - 1], byCls(el, "pfapp-del")[0], "last child");
  assert.ok(kids.indexOf(byCls(el, "pfv-ferr")[0]) < kids.indexOf(byCls(el, "pfapp-del")[0]));
  // While a POST of the card is out, the button is off (the busy guard of every control of the card).
  let release;
  t.box.postHold = new Promise((r) => { release = r; });
  t.box.postFail = null;
  btn(cardOf(t, "cost-watch"), "Run now (3 left today)").click();
  await tick();
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Delete…").disabled, true);
  release();
  await tick();
});

// ---- final review B: Turn off, Turn on, and no button the server refuses ---------------------------------------------------------------

test("B-I1: Turn off asks first, then POSTs …/disable from the signed-in page and draws the off card it gets back", async () => {
  const off = card({ state: "off", enabled: false, state_text: "Off: nothing runs; its data is kept", run_now_left: 3 });
  const t = await show({ appsList: list(card({ state: "approved", approved: true })), postReply: { app: off } });
  t.run("pfappRegisterHook")("enable", () => {});
  const b = btn(cardOf(t, "cost-watch"), "Turn off");
  assert.ok(b, "an approved card has Turn off");
  assert.strictEqual(b.getAttribute("aria-label"), "Turn off cost-watch");
  b.click();
  await tick();
  assert.strictEqual(t.box.asked.length, 1);
  assert.strictEqual(t.box.asked[0].title, "Turn off cost-watch?");
  assert.strictEqual(t.box.asked[0].confirmLabel, "Turn off");
  assert.deepStrictEqual(postsOf(t), [["/api/projects/infra-prod/apps/cost-watch/disable", "POST", "same-origin", "application/json", "{}"]]);
  const c = cardOf(t, "cost-watch");
  assert.deepStrictEqual(texts(c, "chip").filter((x) => x === "Off"), ["Off"]);
  assert.ok(btn(c, "Turn on"), "the card it got back offers Turn on");
  assert.strictEqual(btn(c, "Turn off"), undefined);
});

test("B-I1: a Turn off that is not confirmed posts nothing; a refusal's words stay on the card", async () => {
  const t = await show({ appsList: list(card({ state: "approved", approved: true })), answer: false });
  btn(cardOf(t, "cost-watch"), "Turn off").click();
  await tick();
  assert.deepStrictEqual(t.box.posts, []);
  t.box.answer = true;
  t.box.postFail = Object.assign(new Error("the audit row could not be written, so nothing was changed"), { status: 500 });
  btn(cardOf(t, "cost-watch"), "Turn off").click();
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["the audit row could not be written, so nothing was changed"]);
});

test("B-I1: Turn off is on every enabled card, a problem or a run in progress included, with the run's note", async () => {
  const running = card({ app: "a-run", state: "running", state_text: "Running", running: Object.assign({}, RUN, { state: "running" }) });
  const sick = card({ app: "a-sick", state: "approved", approved: true, problems: [{ kind: "account", text: "no token", fix: "open_accounts" }] });
  const t = await show({ appsList: list(running, sick) });
  assert.ok(btn(cardOf(t, "a-run"), "Turn off"));
  assert.ok(btn(cardOf(t, "a-sick"), "Turn off"));
  btn(cardOf(t, "a-run"), "Turn off").click();
  await tick();
  assert.deepStrictEqual(Array.from(t.box.asked[0].notes), ["The run in progress finishes; nothing starts after it."]);
});

test("B-I1: an off card has Turn on, which opens F3's Turn on dialog for this project and app; no hook, no button", async () => {
  const offCard = card({ state: "off", enabled: false, state_text: "Off: nothing runs; its data is kept" });
  const t = await show({ appsList: list(offCard) });
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Turn on"), undefined, "no hook: no button");
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-nohook"), ["This needs a screen that is not built yet"]);
  const seen = [];
  t.run("pfappRegisterHook")("enable", (project, app) => seen.push([project, app]));
  t.run("pfappRepaint")();
  btn(cardOf(t, "cost-watch"), "Turn on").click();
  assert.deepStrictEqual(seen, [["infra-prod", "cost-watch"]]);
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Turn off"), undefined);
});

test("B-m3: with the apps store read-only the block says so, and no card has a run, time, Turn off or Turn on button", async () => {
  const cards = [card(), card({ app: "a-approved", state: "approved", approved: true }), card({ app: "an-off", state: "off", enabled: false, state_text: "Off" })];
  const t = await show({ appsList: Object.assign(list(...cards), { read_only: true }) });
  t.run("pfappRegisterHook")("enable", () => {});
  t.run("pfappRegisterHook")("delete", () => {});
  t.run("pfappRepaint")();
  assert.deepStrictEqual(texts(apps(t), "pfapp-readonly"), ["A newer CuliBox made the apps store, so apps can be looked at but not changed"]);
  for (const c of cards) {
    const labels = buttons(cardOf(t, c.app)).map((b) => b.textContent);
    for (const bad of ["Run trial (3 left today)", "Run now (3 left today)", "Change time", "Turn off", "Turn on", "Approve"]) assert.ok(!labels.includes(bad), c.app + " offers " + bad);
    const del = btn(cardOf(t, c.app), "Delete…");
    assert.strictEqual(del.getAttribute("aria-disabled"), "true", c.app + ": Delete is off");
    assert.deepStrictEqual(texts(cardOf(t, c.app), "pfapp-delwhy"), [], "the block's one line says it; the card does not repeat it");
  }
  // A writable store says nothing and keeps its buttons.
  t.box.appsList = list(...cards);
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.deepStrictEqual(texts(apps(t), "pfapp-readonly"), []);
  assert.ok(btn(cardOf(t, "a-approved"), "Run now (3 left today)"));
});

test("B-m3: Delete is off while a run is running and says why on the card; the hook is not called", async () => {
  const running = card({ state: "running", state_text: "Running", running: Object.assign({}, RUN, { state: "running" }) });
  const t = await show({ appsList: list(running, card({ app: "idle", state: "approved", approved: true })) });
  const seen = [];
  t.run("pfappRegisterHook")("delete", (c) => seen.push(c.app));
  t.run("pfappRepaint")();
  const b = btn(cardOf(t, "cost-watch"), "Delete…");
  assert.strictEqual(b.getAttribute("aria-disabled"), "true");
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-delwhy"), ["This app is running; wait for the run to end"]);
  b.click();
  assert.deepStrictEqual(seen, []);
  assert.strictEqual(btn(cardOf(t, "idle"), "Delete…").getAttribute("aria-disabled"), null);
  assert.deepStrictEqual(texts(cardOf(t, "idle"), "pfapp-delwhy"), []);
  btn(cardOf(t, "idle"), "Delete…").click();
  assert.deepStrictEqual(seen, ["idle"]);
});

// B-m2: the card poll follows the apps being on screen. The phone's editor (and the desktop's legacy editor, after Edit) is on screen
// while the Settings dialog is open and drilled into the project; closing the dialog or going back to the list ends the poll.
test("B-m2: the poll stops when the phone's project editor is closed, or left by Back", async () => {
  const running = card({ state: "running", state_text: "Running", running: Object.assign({}, RUN, { state: "running" }) });
  const t = page({ appsList: list(running), selectedProfile: "infra-prod" }, { phone: true });
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(t.box.timers.length, 1, "polling while the editor is open");
  const reads = () => t.box.gets.filter(([p]) => p === "/api/projects/infra-prod/apps").length;
  let n = reads();
  t.box.fire();
  await tick();
  assert.strictEqual(reads(), n + 1, "read again while the editor is open");
  assert.strictEqual(t.box.timers.length, 1);
  // The dialog is closed (Esc): the planned read does nothing and plans nothing.
  t.els["settings-modal"].open = false;
  n = reads();
  t.box.fire();
  await tick();
  assert.strictEqual(reads(), n, "nothing read after the editor closed");
  assert.strictEqual(t.box.timers.length, 0, "and nothing planned");
  // Back to the list inside the open dialog (the class "editing" goes).
  t.els["settings-modal"].open = true;
  await t.box.pfappReload("infra-prod");
  await tick();
  assert.strictEqual(t.box.timers.length, 1);
  t.els["settings-modal"].classList.remove("editing");
  n = reads();
  t.box.fire();
  await tick();
  assert.strictEqual(reads(), n, "nothing read after Back");
  assert.strictEqual(t.box.timers.length, 0);
});

test("B-m2: on the desktop, a project's page closed (the dialog's as-page gone, the dialog shut) is not polled either", async () => {
  const running = card({ state: "running", state_text: "Running", running: Object.assign({}, RUN, { state: "running" }) });
  const t = await show({ appsList: list(running), selectedProfile: "infra-prod" });
  assert.strictEqual(t.box.timers.length, 1);
  t.els["settings-modal"].classList.remove("as-page"); // the page was closed; a stale selectedProfile is left behind
  const n = t.box.gets.length;
  t.box.fire();
  await tick();
  assert.strictEqual(t.box.gets.length, n, "nothing read once the page is closed");
  assert.strictEqual(t.box.timers.length, 0);
});

// ---- an app that runs without a sign-in -----------------------------------------------------------------------------------------------------

const ownCard = (unattended, over) => card(Object.assign({
  state: "approved", approved: true, state_text: "Approved: it runs on its schedule, and Run now works", needs_hash: "h1", unattended,
  approval: { id: "a1", state: "approved", term: "until_stopped", ends: "", renew: false, power_digest: "d1", hosts: [], paid: [],
    targets: unattended.map((u) => ({ provider: "aws", connection: u.connection, account: "123456789012", identity: "x", narrowed_by: "premade_role", actions: ["ce:GetTags"] })) },
}, over));

for (const phone of [false, true]) {
  test("an own role that does not work: its words with Fix and Turn off, and no run button" + (phone ? " (phone)" : ""), async () => {
    const text = 'The key for the connection "sandbox" is gone: press Fix or Turn off';
    const t = phone ? page({ appsList: list(ownCard([{ connection: "sandbox", state: "broken", text }])), selectedProfile: "infra-prod" }, { phone }) : await show({ appsList: list(ownCard([{ connection: "sandbox", state: "broken", text }])) });
    if (phone) { await t.box.pfappReload("infra-prod"); await tick(); }
    const c = byCls(phone ? t.els["pf-apps-list"] : apps(t), "pfapp-app")[0];
    const line = byCls(c, "pfapp-problem");
    assert.deepStrictEqual(line.map((p) => p.textContent), [text + " Fix Turn off"]);
    assert.strictEqual(buttons(byCls(line[0], "pfapp-pair")[0]).length, 2, "kept on one line, away from the app's own Stop");
    assert.deepStrictEqual(buttons(line[0]).map((b) => b.getAttribute("aria-label")), ['Fix running without a sign-in on "sandbox"', 'Turn off running without a sign-in on "sandbox"']);
    assert.ok(!buttons(c).some((b) => /^Run (now|trial)/.test(b.textContent)));
    assert.deepStrictEqual([texts(c, "pfapp-state"), texts(c, "pfapp-k-next"), texts(c, "pfapp-k-own")], [[], [], []]);
    const seen = [];
    t.box.unattOpen = (conn) => { seen.push("open " + conn); };
    t.box.unattTurnOffAsk = (conn) => { seen.push("off " + conn); };
    for (const b of buttons(line[0])) b.click();
    assert.deepStrictEqual(seen, ["open sandbox", "off sandbox"]);
  });
}

test("two of them: each has its own buttons with a key of its own, and one that works says so quietly", async () => {
  const bad = (connection) => ({ connection, state: "off", text: 'It is off for "' + connection + '"' });
  const t = await show({ appsList: list(ownCard([bad("a"), bad("b")]), ownCard([{ connection: "a", state: "on" }], { app: "idle" })) });
  const keys = byCls(cardOf(t, "cost-watch"), "pfapp-problem").flatMap((p) => buttons(p).map((b) => b.dataset.k));
  assert.strictEqual(new Set(keys).size, 4, keys.join(" "));
  const line = byCls(cardOf(t, "idle"), "pfapp-k-own");
  assert.deepStrictEqual(line.map((p) => p.textContent), ["Runs without you."]);
  assert.ok(line[0].classList.contains("muted") && !line[0].classList.contains("pfapp-warn"));
});

test("a trial that could not start is told on the card after the poll", async () => {
  const t = await show({ appsList: list(card()), postReply: { app: card() } });
  btn(cardOf(t, "cost-watch"), "Run trial (3 left today)").click();
  await tick();
  t.box.appsList = list(card({ not_started: { at: "2026-12-24T14:00:00+07:00", trigger: "trial", text: "boxes do not work here" } }));
  t.box.fire();
  await tick();
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-k-notstarted");
  assert.deepStrictEqual(line.map((p) => p.textContent), ["The trial could not start: boxes do not work here"]);
  assert.ok(line[0].classList.contains("pfapp-warn"));
});

test("a change of how a connection signs in: the cards on screen are read again", async () => {
  const t = await show({ appsList: list(ownCard([{ connection: "a", state: "broken", text: "x" }])) });
  t.box.appsList = list(ownCard([{ connection: "a", state: "on" }]));
  t.run("pfappOwnChanged")();
  await tick();
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfapp-k-own"), ["Runs without you."]);
});

// ---- an app that reads GitHub ------------------------------------------------------------------------------------------------------------

const GH_TARGET = { provider: "github", connection: "github:acme", account: "acme", identity: "github-app:main:Iv1.abc", narrowed_by: "per_task", actions: ["contents:read"], app: "main", repos: ["shop-web"] };
const GH_DOC = () => doc({ github: { owners: [{ owner: "acme", app: "main", repos: ["shop-web"] }], app_permissions: { vulnerability_alerts: "read" } } });
const GH_ROW = { github_owners: ["acme"], github_repos: [{ owner: "acme", repos: ["shop-web"] }], github_permissions: { contents: "read" } };
const GH_MISSING = { kind: "github_permission", text: "this project does not let apps read Dependabot alerts yet", fix: "allow_github", source: "github", permissions: ["vulnerability_alerts"], rev: "rev-of-the-entry" };
const allowed = (t) => t.box.posts.map((p) => [p.path, JSON.parse(p.opt.body)]);

test("Allow for apps posts what the problem names; the cards and the project are read again, so the button goes by itself", async () => {
  const t = await show({ appsList: list(card({ problems: [GH_MISSING] })) });
  const line = byCls(cardOf(t, "cost-watch"), "pfapp-problem")[0];
  assert.ok(line.textContent.startsWith("This project does not let apps read Dependabot alerts yet"));
  t.box.appsList = list(card());
  t.box.docs["infra-prod"] = Object.assign(GH_DOC(), { rev: "r7" });
  btn(line, "Allow for apps").click();
  await tick(8);
  assert.deepStrictEqual(allowed(t), [["/api/projects/infra-prod/apps/cost-watch/allow-github", { rev: "rev-of-the-entry" }]]);
  assert.strictEqual(btn(cardOf(t, "cost-watch"), "Allow for apps"), undefined);
  assert.strictEqual(t.run("pfvState.doc.rev"), "r7", "the page holds the project as it is now, so its next Save is taken");
});

test("a block opened and typed in while the project is read again after a press keeps its text; the list row is fresh all the same", async () => {
  for (const opened of [true, false]) {
    let answer, held = null;
    const t = await show({ appsList: list(card({ problems: [GH_MISSING] })) });
    const fresh = async () => { t.box.profiles = [row({ note: "fresh" })]; return true; };
    t.box.loadProfiles = fresh;
    t.box.refreshProfilesQuiet = fresh;
    const api = t.box.api;
    t.box.api = (p, opt) => (p === "/api/profiles/infra-prod" && !(opt && opt.method) ? (held = new Promise((r) => { answer = () => r(Object.assign(GH_DOC(), { rev: "r7" })); })) : api(p, opt));
    btn(cardOf(t, "cost-watch"), "Allow for apps").click();
    await tick(8);
    assert.ok(held, "the project's read is out");
    if (opened) {
      btn(block(t, "access"), "Edit").click();
      assert.strictEqual(t.box.pfvAddRow("access", { kind: "domain" }), true);
      const site = t.els["pfv-in"].all((n) => n.dataset.pfvField === "domain:0")[0];
      site.value = "api.example.com";
      site.oninput();
    }
    answer();
    await tick(8);
    assert.strictEqual(t.run("pfappProject('infra-prod').note"), "fresh", "opened: " + opened);
    if (opened) {
      assert.strictEqual(t.run("pfvState.openBlock"), "access");
      assert.strictEqual(t.run("pfvState.edits.access.values.domains[0].host"), "api.example.com");
      assert.strictEqual(t.run("pfvState.doc.rev"), "r1", "its Save is refused as changed elsewhere, with Reload");
    } else assert.strictEqual(t.run("pfvState.doc.rev"), "r7");
  }
});

test("Allow for apps on a project that was changed meanwhile: the reason is on the card, and the cards are read again", async () => {
  const t = await show({ appsList: list(card({ problems: [GH_MISSING] })), postFail: Object.assign(new Error("this project changed since you looked at it; nothing was saved, look at it again"), { status: 409, code: "project_changed" }) });
  const before = t.box.gets.length;
  t.box.appsList = list(card({ problems: [Object.assign({}, GH_MISSING, { rev: "newer" })] }));
  btn(cardOf(t, "cost-watch"), "Allow for apps").click();
  await tick(8);
  assert.deepStrictEqual(texts(cardOf(t, "cost-watch"), "pfv-ferr"), ["This project was changed meanwhile, so nothing was saved. This is how it is now."]);
  assert.ok(t.box.gets.length > before);
  t.box.postFail = null;
  btn(cardOf(t, "cost-watch"), "Allow for apps").click();
  await tick(8);
  assert.deepStrictEqual(allowed(t)[1][1], { rev: "newer" });
});

test("a project that cannot be changed has no Allow for apps: the card says where it can be", async () => {
  for (const phone of [false, true]) {
    const over = { appsList: list(card({ problems: [GH_MISSING] })), profiles: [row({ editable: false, source: "config" })] };
    const t = phone ? page(over, { phone }) : await show(over);
    if (phone) { await t.box.pfappReload("infra-prod"); await tick(); }
    const c = phone ? byCls(t.els["pf-apps-list"], "pfapp-app")[0] : cardOf(t, "cost-watch");
    assert.strictEqual(btn(c, "Allow for apps"), undefined);
    assert.deepStrictEqual(texts(c, "pfapp-note"), ["infra-prod is set in config.json: add vulnerability_alerts to app_permissions of its github there, or Duplicate it to change it."]);
  }
});

test("an open block of the page keeps what was typed when an app's press changes the project", async () => {
  const t = await show({ appsList: list(card({ problems: [GH_MISSING] })) });
  t.box.pfvOpenBlock("access");
  await tick();
  btn(cardOf(t, "cost-watch"), "Allow for apps").click();
  await tick(8);
  assert.strictEqual(t.run("pfvState.openBlock"), "access");
  assert.strictEqual(t.run("pfvState.doc.rev"), "r1");
});

test("the phone's editor is filled again after the press, so its next Save is taken; one that holds changes is left as it is", async () => {
  // The last: something is typed while the project is read.
  for (const answers of [[false, false], [true], [false, true]]) {
    const dirty = answers.includes(true);
    const filled = [];
    const t = page({ appsList: list(card({ problems: [GH_MISSING] })), selectedProfile: "infra-prod", docs: { "infra-prod": Object.assign(GH_DOC(), { rev: "r7" }) }, pfFormIsDirty: () => answers.shift(), fillForm: (d) => { filled.push(d.rev); } }, { phone: true });
    await t.box.pfappReload("infra-prod");
    t.box.appsList = list(card());
    btn(t.els["pf-apps-list"], "Allow for apps").click();
    await tick(8);
    assert.deepStrictEqual(filled, dirty ? [] : ["r7"]);
    assert.strictEqual(btn(t.els["pf-apps-list"], "Allow for apps"), undefined, "the cards are read again either way");
  }
});

test("what needs the person stands out on the card; the count of findings is in the quiet words", async () => {
  const t = await show({ appsList: list(card({ state: "approved", approved: true, needs_you: 3, open_findings: 9, findings_run: RUN.id }), card({ app: "calm", state: "approved", approved: true, needs_you: 0, open_findings: 9, findings_run: RUN.id })) });
  const l = byCls(cardOf(t, "cost-watch"), "pfapp-k-needs")[0];
  assert.strictEqual(l.textContent, "3 things need you");
  assert.ok(hasCls("pfapp-warn")(l) && !hasCls("muted")(l));
  assert.strictEqual(byCls(cardOf(t, "cost-watch"), "pfapp-k-findings").length, 0);
  assert.ok(hasCls("muted")(byCls(cardOf(t, "calm"), "pfapp-k-findings")[0]));
});

test("See on a card of an app on GitHub lists the reads in words, then the repositories", async () => {
  const c = card({ state: "approved", approved: true, approval: { id: "1", state: "approved", term: "until_stopped", ends: "", renew: false, targets: [GH_TARGET], live_targets: [GH_TARGET], hosts: [], paid: [], power_digest: "d" } });
  const t = await show({ appsList: list(c) });
  btn(cardOf(t, "cost-watch"), "See").click();
  const g = byCls(cardOf(t, "cost-watch"), "appsee-group")[0];
  assert.deepStrictEqual(texts(g, "appsee-head"), ["acme on GitHub", "1 repository"]);
  const uls = g.all((n) => n.tag === "ul");
  assert.deepStrictEqual(uls.map((u) => u.children.map((li) => li.textContent)), [["Code"], ["shop-web"]]);
  assert.deepStrictEqual(uls.map((u) => hasCls("mono")(u)), [false, true]);
  assert.deepStrictEqual(texts(g, "appsee-note"), ["Limited to these reads in these repositories"]);
});

test("a repository added in the project's own editor: the page says the app waits for a confirm, by its name on the card, and reads the cards again", async () => {
  const approval = { id: "1", state: "approved", term: "until_stopped", ends: "", renew: false, targets: [GH_TARGET], live_targets: [GH_TARGET], hosts: [], paid: [], power_digest: "d" };
  const t = await show({ ghApps: ["main"], docs: { "infra-prod": GH_DOC() }, profiles: [row(GH_ROW)], appsList: list(card({ app: "watch", state: "approved", approved: true, approval })) });
  t.box.pfvOpenBlock("access");
  await tick();
  const before = t.box.gets.length;
  t.run('pfvState.edits.access.values.gh[0].repos = "shop-web, docs-site"');
  btn(block(t, "access"), "Save").click();
  await tick(8);
  assert.strictEqual(t.box.puts.length, 1);
  assert.deepStrictEqual(t.box.puts[0].github.app_permissions, { vulnerability_alerts: "read" });
  assert.ok(t.els["pfv-in"].textContent.includes("watch will wait for you to confirm the new repositories."));
  assert.ok(t.box.gets.length > before);
});
