"use strict";
// apprun.js (apps phase 1, task F4): the run history page and the run detail page of an app (#app-runs-page, a page of pagehost.js on
// the desktop, a modal on the phone). The scripts run in a vm context with NO require (as the browser runs them): appsmodel.js,
// apprunmodel.js, the REAL mdsafe.js and apprun.js, with the REAL vendored marked. DOMPurify cannot run in node (no DOM parser here), so a
// stand-in records what it is handed and gives back, per test, a fragment of what DOMPurify could leave; the walk (mdsafe.js) then runs
// on it for real. That the real DOMPurify leaves nothing that loads or runs is the browser check's (F7, carried in the task report).
//
// The fake elements are built for both halves: what apprun.js touches (text, class, children, click) and what mdsafe.js's walk touches
// (attributes in order, localName, replaceWith, before, querySelectorAll("*")). Writing innerHTML, outerHTML or insertAdjacentHTML on any
// of them throws: no text of the report, or of any server field, may become markup except through mdRenderFragment.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const marked = require("../static/vendor/marked.min.js");

class Text {
  constructor(t) { this.text = String(t); this.parentNode = null; this.localName = "#text"; }
  get textContent() { return this.text; }
  remove() { if (this.parentNode) { this.parentNode.children.splice(this.parentNode.children.indexOf(this), 1); this.parentNode = null; } }
}
class Node {
  constructor(tag, doc) {
    this.localName = tag; this.ownerDocument = doc; this.attributes = []; this.children = []; this.parentNode = null; this.own = "";
    this.listeners = {}; this.hidden = false; this.disabled = false; this.dataset = {}; this.open = false;
  }
  get tag() { return this.localName; }
  get childNodes() { return this.children; }
  get className() { return this.getAttribute("class") || ""; }
  set className(v) { this.setAttribute("class", v); }
  get id() { return this.getAttribute("id") || ""; }
  set id(v) { this.setAttribute("id", v); }
  get type() { return this.getAttribute("type") || ""; }
  set type(v) { this.setAttribute("type", v); }
  get href() { return this.getAttribute("href") || ""; }
  set href(v) { this.setAttribute("href", v); }
  get download() { return this.getAttribute("download") || ""; }
  set download(v) { this.setAttribute("download", v); }
  set innerHTML(v) { throw new Error("innerHTML written: " + String(v).slice(0, 80)); }
  get innerHTML() { throw new Error("innerHTML read"); }
  set outerHTML(v) { throw new Error("outerHTML written"); }
  insertAdjacentHTML() { throw new Error("insertAdjacentHTML called"); }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  // As a browser does: the text becomes one text node (so it moves with the node's children).
  set textContent(v) { this.children.forEach((c) => { c.parentNode = null; }); this.children = []; this.own = ""; if (String(v) !== "") this.appendChild(String(v)); }
  getAttribute(n) { const a = this.attributes.find((x) => x.name === n); return a ? a.value : null; }
  hasAttribute(n) { return this.getAttribute(n) !== null; }
  setAttribute(n, v) { const a = this.attributes.find((x) => x.name === n); if (a) a.value = String(v); else this.attributes.push({ name: n, value: String(v) }); }
  removeAttribute(n) { this.attributes = this.attributes.filter((x) => x.name !== n); }
  appendChild(c) {
    if (typeof c === "string") c = new Text(c);
    if (c.localName === "#fragment") { for (const k of c.children.slice()) this.appendChild(k); return c; }
    if (c.parentNode) c.remove();
    c.parentNode = this;
    this.children.push(c);
    return c;
  }
  append(...cs) { for (const c of cs) this.appendChild(c); }
  replaceChildren(...cs) { this.children.forEach((c) => { c.parentNode = null; }); this.children = []; this.own = ""; this.append(...cs); }
  remove() { if (this.parentNode) { this.parentNode.children.splice(this.parentNode.children.indexOf(this), 1); this.parentNode = null; } }
  replaceWith(n) { const p = this.parentNode; const i = p.children.indexOf(this); this.remove(); if (n.parentNode) n.remove(); n.parentNode = p; p.children.splice(i, 0, n); }
  before(n) { const p = this.parentNode; const i = p.children.indexOf(this); if (n.parentNode) n.remove(); n.parentNode = p; p.children.splice(i, 0, n); }
  contains(n) { for (let x = n; x; x = x.parentNode) if (x === this) return true; return false; }
  // Elements in document order, as an array: apprun.js must not rely on that (a browser gives a NodeList), so it only ever reads them
  // through Array.from. Only "*" is asked here (mdsafe.js's walk).
  querySelectorAll(sel) {
    assert.strictEqual(sel, "*", "only the walk's selector");
    const out = [];
    const visit = (n) => { for (const c of n.children) { if (c instanceof Node) { out.push(c); visit(c); } } };
    visit(this);
    return out;
  }
  addEventListener(t, fn) { (this.listeners[t] = this.listeners[t] || []).push(fn); }
  fire(t, init) { const ev = Object.assign({ type: t, preventDefault() { this.defaultPrevented = true; } }, init); for (const fn of this.listeners[t] || []) fn(ev); return ev; }
  focus() { this.ownerDocument.activeElement = this; }
  scrollIntoView(o) { (this.ownerDocument.scrolled = this.ownerDocument.scrolled || []).push([this, o]); }
  click() { if (this.disabled || this.getAttribute("aria-disabled") === "true") return; if (this.onclick) this.onclick({ target: this }); this.fire("click"); }
  showModal() { this.open = true; }
  close() { if (!this.open) return; this.open = false; this.fire("close"); }
  all(pred, out = []) { for (const c of this.children) { if (!(c instanceof Node)) continue; if (pred(c)) out.push(c); c.all(pred, out); } return out; }
}
const hasCls = (cls) => (n) => n.className.split(/\s+/).includes(cls);
const byCls = (root, cls) => root.all(hasCls(cls));
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const btn = (root, label) => root.all((n) => n.tag === "button" && n.textContent.trim() === label)[0];
const tick = async (n) => { for (let i = 0; i < (n || 6); i++) await new Promise((r) => setImmediate(r)); };

const P = "/api/projects/infra-prod/apps/cost-watch";
const RUN = (over) => Object.assign({ id: "fedcba9876543210", trigger: "trial", state: "succeeded", class: "ok",
  created: "2026-12-18T14:00:00+07:00", started: "2026-12-18T14:00:05+07:00", ended: "2026-12-18T14:09:35+07:00", cost_usd: 0.42 }, over);
const DETAIL = (over) => Object.assign({
  run: RUN(), agent_retries: 0, check_result: "pass", has_report: true, declared_is_current: true,
  steps: [
    { step: "collect", attempt: 1, kind: "code", state: "succeeded", class: "ok", cost_usd: 0, paid_requests: 6, narrowed: true,
      started: "2026-12-18T14:00:05+07:00", ended: "2026-12-18T14:01:05+07:00" },
    { step: "think", attempt: 1, kind: "agent", state: "failed", class: "schema_invalid", reason: "the answer did not match its schema", cost_usd: 0.2, narrowed: true,
      started: "2026-12-18T14:01:05+07:00", ended: "2026-12-18T14:04:05+07:00" },
    { step: "think", attempt: 2, kind: "agent", state: "succeeded", class: "ok", cost_usd: 0.22, narrowed: true,
      started: "2026-12-18T14:04:05+07:00", ended: "2026-12-18T14:08:05+07:00" },
    { step: "check", attempt: 1, kind: "code", state: "skipped", text: "did not run: its condition was false", cost_usd: 0, narrowed: true },
  ],
  map: [
    { id: "collect", kind: "code", inputs: [], files: [], state: "succeeded", class: "ok" },
    { id: "think", kind: "agent", inputs: ["collect"], files: [], state: "succeeded", class: "ok" },
    { id: "check", kind: "code", inputs: ["think"], when: "think.count > 0", files: [], state: "skipped", text: "did not run: its condition was false" },
  ],
  measured: {
    hosts_reached: { "api.anthropic.com": 2 }, declared_hosts: ["api.anthropic.com"], paid: [], charged_usd: 0, agent_cost_usd: 0.42, agent_budget_usd: 1,
    not_narrowed: [], declared_actions: { demo: ["ce:GetCostAndUsage"] },
    mints: [{ connection: "prod", outcome: "minted", account_id: "123456789012", role_arn: "arn:aws:iam::123456789012:role/reader", full_access: false, count: 2 }],
    mints_truncated: false,
  },
}, over);
const CARD = (over) => Object.assign({ app: "cost-watch", project: "infra-prod", state: "trial", state_text: "Waiting for your trial and approval", problems: [] }, over);

// A text response as fetch gives it: chunks through body.getReader, or only text() when chunks is null.
function textRes(body, o) {
  const opt = o || {};
  const status = opt.status || 200;
  const bytes = Buffer.from(String(body), "utf8");
  const res = {
    ok: status >= 200 && status < 300, status, statusText: "x",
    headers: { get: (k) => (k === "Content-Length" && opt.length !== undefined ? String(opt.length) : null) },
    json: async () => JSON.parse(String(body)),
    text: async () => String(body),
    cancelled: false,
  };
  if (opt.chunks !== null) {
    const size = opt.chunk || 65536;
    let at = 0;
    res.body = {
      getReader: () => ({
        read: async () => { if (at >= bytes.length) return { done: true }; const v = new Uint8Array(bytes.subarray(at, at + size)); at += size; res.read = at; return { done: false, value: v }; },
        cancel: () => { res.cancelled = true; return Promise.resolve(); },
      }),
      cancel: () => { res.cancelled = true; return Promise.resolve(); },
    };
  }
  return res;
}

function page(over, o) {
  const opts = o || {};
  const doc = {};
  const els = {};
  for (const [id, tag] of [["app-runs-page", "dialog"], ["apprun-title", "h1"], ["apprun-desc", "p"], ["apprun-body", "div"], ["apprun-back", "button"]]) {
    els[id] = new Node(tag, doc);
    els[id].id = id;
  }
  Object.assign(doc, {
    createElement: (t) => new Node(t, doc), createTextNode: (t) => new Text(t),
    getElementById: (id) => els[id] || null,
    hidden: false, listeners: {},
    addEventListener(t, fn) { (doc.listeners[t] = doc.listeners[t] || []).push(fn); },
    fire(t) { for (const fn of doc.listeners[t] || []) fn({ type: t }); },
  });
  // Timers as the page sets them: held until a test fires them (fireTimers), so a poll is seen planned, fired and cleared.
  const timers = new Map();
  let timerSeq = 0;
  const box = Object.assign({
    document: doc, Promise, JSON, Date, Math, Array, Object, Set, Map, String, Number, Error, Uint8Array, TextDecoder, isFinite, isNaN, encodeURIComponent,
    console: { log() {}, warn() {}, error() {} },
    marked, gets: [], posts: [], fetches: [], opened: [], back: [], reloads: [], hooks: {}, timers, apiThrow: null, asked: [],
    openAgentLink: (url) => { box.asked.push(url); },
    setTimeout: (fn, ms) => { timerSeq++; timers.set(timerSeq, { fn, ms }); return timerSeq; },
    clearTimeout: (id) => { timers.delete(id); },
    detail: DETAIL(), runsPages: { "": { runs: [RUN()] } }, card: CARD(), apiFail: null, postFail: null, postReply: null,
    findings: null, // the findings reply of a run; null: none kept (404)
    texts: {}, // path -> textRes
    page: opts.phone ? "" : "app-runs-page",
    sanitized: [],
    // DOMPurify's stand-in: records what it is handed (the HTML marked made, and the config) and gives back the test's fragment.
    purifyMake: null,
    DOMPurify: { sanitize: (html, cfg) => { box.sanitized.push({ html, cfg }); return box.purifyMake ? box.purifyMake(html, doc) : frag(doc, el(doc, "p", {}, "rendered")); } },
    api: async (p, opt) => {
      const method = (opt && opt.method) || "GET";
      if (method === "POST") { box.posts.push({ path: p, opt }); if (box.postFail) throw box.postFail; return box.postReply; }
      box.gets.push([p, opt]);
      if (box.apiFail && box.apiFail.test(p)) throw Object.assign(new Error("the server said no"), { status: 500 });
      if (box.apiThrow) { const e = box.apiThrow(p); if (e) throw e; }
      if (p === P) return { app: box.card };
      if (p === P + "/skill-changes") return { changes: [] }; // nothing written into a skill (apprunuse.test.js has the list)
      const m = /^\/api\/projects\/infra-prod\/apps\/cost-watch\/runs\?limit=50(?:&before=([0-9a-f]+))?$/.exec(p);
      if (m) return JSON.parse(JSON.stringify(box.runsPages[m[1] || ""] || { runs: [] }));
      if (/\/runs\/[0-9a-f]{16}\/findings$/.test(p)) {
        // The run's findings (task 3): null is a run with no report.json (404, no section).
        if (typeof box.findings === "function") return box.findings(p);
        if (!box.findings) throw Object.assign(new Error("this run has no findings"), { status: 404, code: "no_report" });
        return JSON.parse(JSON.stringify(box.findings));
      }
      if (/\/runs\/[0-9a-f]{16}$/.test(p)) return JSON.parse(JSON.stringify(box.detail));
      throw new Error("unexpected GET " + p);
    },
    fetch: async (p, opt) => {
      box.fetches.push([p, opt]);
      const r = box.texts[p];
      if (!r) return textRes(JSON.stringify({ error: "this step kept no output", code: "no_output" }), { status: 404 });
      return typeof r === "function" ? r() : r;
    },
    openDialog: (id) => { box.opened.push(id); els[id].open = true; return els[id]; },
    currentPage: () => (els["app-runs-page"].open ? box.page : ""),
    pfappRegisterHook: (name, fn) => { box.hooks[name] = fn; },
    pfappOpenFromLibrary: async (entry) => { box.back.push(entry); els["app-runs-page"].close(); return "opened"; },
    pfappReload: (name) => { box.reloads.push(name); },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "apprunmodel.js", "mdsafe.js", "apprunedit.js", "apprunuse.js", "apprun.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const fireTimers = () => { const due = [...timers.values()]; timers.clear(); for (const t of due) t.fn(); };
  return { box, els, doc, body: els["apprun-body"], fireTimers, run: (code) => new vm.Script(code).runInContext(ctx) };
}
function el(doc, tag, attrs, ...kids) {
  const n = new Node(tag, doc);
  for (const [k, v] of Object.entries(attrs || {})) n.setAttribute(k, v);
  for (const k of kids) n.append(k);
  return n;
}
function frag(doc, ...kids) { const f = new Node("#fragment", doc); f.append(...kids); return f; }

const openDetail = async (over, o) => { const t = page(over, o); t.box.hooks.runDetail(t.box.card, "fedcba9876543210"); await tick(); return t; };
const openRuns = async (over, o) => { const t = page(over, o); t.box.hooks.runs(t.box.card); await tick(); return t; };
const node = (t, step) => t.body.all((n) => n.tag === "button" && n.dataset.step === step)[0];

// ---- hooks and the page -------------------------------------------------------------------------------------------------------------

test("apprun.js registers the runDetail and runs hooks of the Apps card; runDetail opens the page on that run", async () => {
  const t = page();
  assert.strictEqual(typeof t.box.hooks.runDetail, "function");
  assert.strictEqual(typeof t.box.hooks.runs, "function");
  t.box.hooks.runDetail(CARD(), "fedcba9876543210");
  await tick();
  assert.deepStrictEqual(t.box.opened, ["app-runs-page"]);
  assert.ok(t.box.gets.some(([p]) => p === P + "/runs/fedcba9876543210"), "the run is read");
  assert.ok(t.box.gets.some(([p]) => p === P), "the card is read again, for Approve");
  for (const [, opt] of t.box.gets) assert.strictEqual(opt && opt.credentials, "same-origin");
  assert.strictEqual(t.els["apprun-title"].textContent, "Trial of cost-watch, Fri 18 Dec 14:00");
  assert.strictEqual(t.els["apprun-desc"].textContent, "Project infra-prod. Times are host time.");
});

test("the real pfv-apps.js takes both hooks (runs is a hook name it knows)", () => {
  const box = { document: { addEventListener() {} }, console, Set, Map, Object, Array, String, JSON, Promise, Date, Math, Error };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "pfv-apps.js", "apprunmodel.js", "mdsafe.js", "apprunedit.js", "apprunuse.js", "apprun.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  assert.strictEqual(new vm.Script('typeof pfappHooks.runDetail + " " + typeof pfappHooks.runs').runInContext(ctx), "function function");
});

// ---- history --------------------------------------------------------------------------------------------------------------------------

test("the history: newest first as the server lists them, in plain words, with skipped_paused and skipped_vm_off said", async () => {
  const t = await openRuns({ runsPages: { "": { runs: [
    RUN({ id: "a000000000000001", trigger: "now" }),
    { id: "a000000000000002", trigger: "schedule", state: "skipped", class: "skipped_vm_off", slot: "2026-12-14T07:00:00+07:00", created: "2026-12-14T07:00:01+07:00", cost_usd: 0 },
    { id: "a000000000000003", trigger: "schedule", state: "skipped", class: "skipped_paused", slot: "2026-12-07T07:00:00+07:00", created: "2026-12-07T07:00:01+07:00", cost_usd: 0 },
    RUN({ id: "a000000000000004", state: "failed", class: "crash", reason: "step collect exited 2" }),
  ] } } });
  assert.strictEqual(t.els["apprun-title"].textContent, "Runs of cost-watch");
  assert.deepStrictEqual(t.box.gets.filter(([p]) => p.includes("/runs?")).map(([p]) => p), [P + "/runs?limit=50"]);
  const rows = byCls(t.body, "apprun-run");
  assert.strictEqual(rows.length, 4);
  assert.deepStrictEqual(texts(rows[0], "apprun-run-when"), ["Fri 18 Dec 14:00 · Run now"]);
  assert.deepStrictEqual(texts(rows[0], "apprun-run-out"), ["Finished"]);
  assert.deepStrictEqual(texts(rows[0], "apprun-run-meta"), ["9 min 30 s · Agent cost $0.42"]);
  assert.deepStrictEqual(texts(rows[1], "apprun-run-out"), ["Skipped, the box VM was off"]);
  assert.deepStrictEqual(texts(rows[1], "apprun-run-when"), ["Mon 14 Dec 07:00 · Scheduled"]);
  assert.deepStrictEqual(texts(rows[2], "apprun-run-out"), ["Skipped, the app was paused"]);
  assert.deepStrictEqual(texts(rows[3], "apprun-run-reason"), ["step collect exited 2"]);
  // A skipped slot has no detail: it is not a button.
  assert.deepStrictEqual(rows.map((r) => r.tag), ["button", "div", "div", "button"]);
  assert.ok(!btn(t.body, "Show more"), "no next cursor: no Show more");
});

test("Show more reads the next page with the before cursor, appends it, and is gone on the last page; one read at a time", async () => {
  const first = { runs: Array.from({ length: 50 }, (_, i) => RUN({ id: "10000000000000" + String(i).padStart(2, "0") })), next: "1000000000000049" };
  const t = await openRuns({ runsPages: { "": first, "1000000000000049": { runs: [RUN({ id: "0fffffffffffffff" })] } } });
  assert.strictEqual(byCls(t.body, "apprun-run").length, 50);
  const more = btn(t.body, "Show more");
  assert.ok(more);
  more.click();
  more.click(); // a second press while the first is reading asks nothing more
  await tick();
  const asked = t.box.gets.filter(([p]) => p.includes("/runs?")).map(([p]) => p);
  assert.deepStrictEqual(asked, [P + "/runs?limit=50", P + "/runs?limit=50&before=1000000000000049"]);
  assert.strictEqual(byCls(t.body, "apprun-run").length, 51);
  assert.ok(!btn(t.body, "Show more"));
});

test("a history row opens its run; All runs goes back to the list already read (not read again)", async () => {
  const t = await openRuns();
  byCls(t.body, "apprun-run")[0].click();
  await tick();
  assert.ok(t.box.gets.some(([p]) => p === P + "/runs/fedcba9876543210"));
  assert.ok(byCls(t.body, "apprun-map").length === 1, "the detail is drawn");
  btn(t.body, "All runs").click();
  await tick();
  assert.strictEqual(t.box.gets.filter(([p]) => p.includes("/runs?")).length, 1);
  assert.strictEqual(byCls(t.body, "apprun-run").length, 1);
});

test("a history that cannot be read says so in the server's words; no runs says so", async () => {
  let t = await openRuns({ apiFail: /\/runs\?/ });
  assert.deepStrictEqual(texts(t.body, "apprun-err"), ["The runs could not be read: the server said no"]);
  t = await openRuns({ runsPages: { "": { runs: [] } } });
  assert.deepStrictEqual(texts(t.body, "apprun-empty"), ["No runs yet"]);
});

// ---- detail: the map --------------------------------------------------------------------------------------------------------------------

test("the map: one node per step in order, each with its state, class, cost and duration", async () => {
  const t = await openDetail();
  const map = byCls(t.body, "apprun-map")[0];
  assert.strictEqual(map.tag, "ol");
  const nodes = map.all((n) => n.tag === "button");
  assert.deepStrictEqual(nodes.map((n) => n.dataset.step), ["collect", "think", "check"]);
  assert.deepStrictEqual(texts(map, "apprun-node-state"), ["Finished", "Finished", "did not run: its condition was false"]);
  assert.deepStrictEqual(texts(map, "apprun-node-meta"), ["$0.00 · 1 min", "$0.42 · 7 min"]);
  assert.deepStrictEqual(texts(map, "apprun-node-kind"), ["Code", "Agent", "Code"]);
  assert.ok(nodes.every((n) => n.getAttribute("aria-pressed") === "false"));
});

test("tapping a node shows its reason and its output (read once, drawn as text); tapping it again closes it", async () => {
  const out = P + "/runs/fedcba9876543210/output/think";
  const t = await openDetail({ texts: { [out]: textRes('{"count":2,"note":"<img src=x onerror=alert(1)>"}') } });
  node(t, "think").click();
  await tick();
  assert.strictEqual(node(t, "think").getAttribute("aria-pressed"), "true");
  const panel = byCls(t.body, "apprun-panel")[0];
  assert.ok(panel.textContent.includes("Attempt 1: Failed, the agent's answer had the wrong shape"), panel.textContent);
  assert.ok(panel.textContent.includes("Reason: the answer did not match its schema"));
  assert.ok(panel.textContent.includes("Attempt 2: Finished"));
  assert.ok(panel.textContent.includes("Takes the output of collect"));
  const pre = byCls(panel, "apprun-out")[0];
  assert.strictEqual(pre.tag, "pre");
  assert.strictEqual(pre.textContent, '{\n  "count": 2,\n  "note": "<img src=x onerror=alert(1)>"\n}');
  assert.strictEqual(pre.children.filter((c) => c instanceof Node).length, 0, "the output is one text, no element");
  assert.strictEqual(t.body.all((n) => n.tag === "img").length, 0);
  assert.deepStrictEqual(t.box.fetches.filter(([p]) => p === out).map(([, o]) => o.credentials), ["same-origin"]);
  // Closed and opened again: the output is not read twice.
  node(t, "think").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-panel").length, 0);
  node(t, "think").click();
  await tick();
  assert.strictEqual(t.box.fetches.filter(([p]) => p === out).length, 1);
});

test("a repaint keeps the keyboard where it was: the tapped step, Show more, a run row", async () => {
  const out = P + "/runs/fedcba9876543210/output/think";
  const t = await openDetail({ texts: { [out]: textRes("{}") } });
  node(t, "think").focus();
  node(t, "think").click();
  await tick();
  assert.strictEqual(t.box.document.activeElement, node(t, "think"), "the new button of the same step has the focus");
  assert.strictEqual(t.box.document.activeElement.getAttribute("aria-pressed"), "true");
  const first = { runs: [RUN({ id: "1000000000000001" })], next: "1000000000000001" };
  const h = await openRuns({ runsPages: { "": first, "1000000000000001": { runs: [RUN({ id: "1000000000000000" })], next: "1000000000000000" } } });
  btn(h.body, "Show more").focus();
  btn(h.body, "Show more").click();
  await tick();
  assert.strictEqual(h.box.document.activeElement, btn(h.body, "Show more"));
});

test("a step whose condition was false says so and asks for no output; a step that kept none says so", async () => {
  const t = await openDetail();
  node(t, "check").click();
  await tick();
  const panel = byCls(t.body, "apprun-panel")[0];
  assert.ok(panel.textContent.includes("did not run: its condition was false"));
  assert.ok(panel.textContent.includes("Runs when think.count > 0"));
  assert.ok(panel.textContent.includes("No output: this step did not run"));
  assert.ok(!t.box.fetches.some(([p]) => p.includes("/output/")));
  node(t, "collect").click();
  await tick();
  assert.ok(byCls(t.body, "apprun-panel")[0].textContent.includes("This step kept no output"));
});

// ---- detail: the measurements -------------------------------------------------------------------------------------------------------

test("the trial's measurements are drawn next to the declared ones: websites, credentials issued (never 'actions used'), money, agent budget", async () => {
  const t = await openDetail();
  const ms = byCls(t.body, "apprun-measures")[0];
  assert.deepStrictEqual(texts(ms, "apprun-h2"), ["What the trial did"]);
  assert.deepStrictEqual(texts(ms, "apprun-h3"), ["Websites", "AWS credentials issued", "Declared AWS actions", "Money charged", "Agent budget"]);
  const all = ms.textContent;
  assert.ok(all.includes("api.anthropic.com: declared, reached 2 times"));
  assert.ok(all.includes("prod: 2 issued (role arn:aws:iam::123456789012:role/reader, account 123456789012)"));
  assert.ok(all.includes("It does not count the AWS calls made with it."));
  assert.ok(all.includes("demo: ce:GetCostAndUsage"));
  assert.ok(all.includes("$0.42 used of $1.00 declared"));
  assert.ok(!/actions? used/i.test(all), all);
  assert.ok(!all.includes("Declared values are for today's settings"));
});

test("declared values of today and a cut credential list are said", async () => {
  const d = DETAIL({ declared_is_current: false });
  d.measured.mints_truncated = true;
  const t = await openDetail({ detail: d });
  const ms = byCls(t.body, "apprun-measures")[0];
  assert.deepStrictEqual(texts(ms, "apprun-note-warn"), ["Declared values are for today's settings", "The list is cut: only the first credential records of this run were counted."]);
});

// ---- detail: the report -----------------------------------------------------------------------------------------------------------------

test("report.md is read as text and drawn ONLY through mdRenderFragment: marked's HTML goes to DOMPurify with MD_PURIFY, as a fragment", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const md = "# Findings\n\n<script>alert(1)</script>\n\n<img src=x onerror=alert(1)>\n\n[click](javascript:alert(1))\n";
  const t = await openDetail({ texts: { [rp]: textRes(md) } });
  assert.deepStrictEqual(t.box.fetches.filter(([p]) => p === rp).map(([, o]) => o.credentials), ["same-origin"]);
  assert.strictEqual(t.box.sanitized.length, 1);
  const { html, cfg } = t.box.sanitized[0];
  marked.setOptions({ breaks: false, gfm: true });
  assert.strictEqual(html, marked.parse(md), "the sanitizer gets exactly what marked made of the report");
  assert.strictEqual(cfg.RETURN_DOM_FRAGMENT, true);
  for (const tag of ["script", "style", "iframe", "object", "embed", "form"]) assert.ok(cfg.FORBID_TAGS.includes(tag), tag);
  assert.ok(cfg.FORBID_ATTR.includes("style"));
  const rep = byCls(t.body, "apprun-report")[0];
  assert.ok(rep.className.split(" ").includes("md-body"));
  assert.strictEqual(rep.textContent, "rendered", "what the sanitizer gave back, and nothing else");
  assert.ok(!t.body.textContent.includes("<script>"), "the raw report is not on the page");
});

test("hostile reports: a remote image, an onerror image, a relative image, raw HTML and a javascript: link load and run nothing", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  // What DOMPurify could leave of the report (it drops script and on* itself; the walk is what stands behind it).
  const purifyMake = (_html, doc) => frag(doc,
    el(doc, "p", {}, el(doc, "img", { src: "https://evil.example/beacon.png", alt: "b" })),
    el(doc, "p", {}, el(doc, "img", { src: "x" })),
    el(doc, "p", {}, el(doc, "img", { src: "chart.png" })),
    el(doc, "p", {}, el(doc, "a", { href: "javascript:alert(1)" }, "click")),
    el(doc, "p", {}, el(doc, "a", { href: "data:text/html,<script>alert(1)</script>" }, "data")),
    el(doc, "p", {}, el(doc, "a", { href: "https://docs.example/page" }, "docs")),
    el(doc, "div", { "data-raw": "1" }, el(doc, "svg", {}, el(doc, "image", { href: "https://evil.example/s.png" }))),
  );
  const t = await openDetail({ texts: { [rp]: textRes("# r\n") }, purifyMake });
  const rep = byCls(t.body, "apprun-report")[0];
  const imgs = rep.all((n) => n.tag === "img");
  assert.strictEqual(imgs.length, 0, "every image that is not inline data is a placeholder");
  assert.deepStrictEqual(texts(rep, "md-blocked").map((s) => s.split(" https")[0]), ["remote image blocked", "image blocked", "image blocked"]);
  const links = rep.all((n) => n.tag === "a" && !n.parentNode.className.includes("md-blocked"));
  assert.deepStrictEqual(links.map((a) => [a.textContent, a.getAttribute("href")]), [["click", null], ["data", null], ["docs", null]]);
  // The ordinary link is gated: its address waits in data-href for the link gate to ask.
  assert.strictEqual(links[2].getAttribute("data-href"), "https://docs.example/page");
  assert.strictEqual(rep.all((n) => n.tag === "image")[0].getAttribute("href"), null);
});

test("a huge table renders inside the report's scroller; deep nesting does not break the page (drawn, or shown as text)", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const table = "| a | b |\n|---|---|\n" + "| 1 | 2 |\n".repeat(5000);
  let t = await openDetail({ texts: { [rp]: textRes(table) } });
  assert.ok(t.box.sanitized[0].html.includes("<table>"));
  assert.strictEqual(byCls(t.body, "apprun-report").length, 1);
  const deep = ">".repeat(4000) + " deep\n" + "- ".repeat(2000) + "x\n";
  t = await openDetail({ texts: { [rp]: textRes(deep) } });
  const rep = byCls(t.body, "apprun-report")[0];
  assert.ok(rep, "the report section is there");
  // The real marked runs out of stack on this (measured: RangeError at 4000 levels); the page shows the text as text instead.
  assert.deepStrictEqual(texts(rep, "apprun-note"), ["Shown as plain text: the report could not be drawn."]);
  assert.strictEqual(rep.all((n) => n.tag === "pre")[0].textContent, deep);
  assert.strictEqual(t.box.sanitized.length, 0);
});

test("when the markup cannot be made, the report is shown as plain text, as text", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const t = await openDetail({ texts: { [rp]: textRes("<img src=x onerror=alert(1)> **x**") }, purifyMake: () => { throw new Error("no"); } });
  const rep = byCls(t.body, "apprun-report")[0];
  const pre = rep.all((n) => n.tag === "pre")[0];
  assert.strictEqual(pre.textContent, "<img src=x onerror=alert(1)> **x**");
  assert.strictEqual(pre.children.filter((c) => c instanceof Node).length, 0);
  assert.strictEqual(rep.all((n) => n.tag === "img").length, 0);
  assert.deepStrictEqual(texts(rep, "apprun-note"), ["Shown as plain text: the report could not be drawn."]);
});

test("a report over the size the page draws: never rendered, never read past the cap, a download link instead", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const max = 256 * 1024;
  // Streamed: the read stops one chunk past the cap and the rest is cancelled.
  const big = textRes("x".repeat(max * 4), { chunk: 65536 });
  let t = await openDetail({ texts: { [rp]: big } });
  assert.strictEqual(t.box.sanitized.length, 0, "nothing was rendered");
  assert.ok(big.cancelled, "the rest of the body was cancelled");
  assert.ok(big.read <= max + 65536, "read " + big.read);
  const line = byCls(t.body, "apprun-big")[0];
  assert.strictEqual(line.textContent.split("Download")[0], "This report is too large to show here. ");
  const a = line.all((n) => n.tag === "a")[0];
  assert.strictEqual(a.getAttribute("href"), rp);
  assert.strictEqual(a.getAttribute("download"), "report.md");
  // Exactly at the cap it is drawn.
  t = await openDetail({ texts: { [rp]: textRes("x".repeat(max)) } });
  assert.strictEqual(t.box.sanitized.length, 1);
  // A Content-Length over the cap is not read at all.
  const told = textRes("x", { length: max + 1 });
  t = await openDetail({ texts: { [rp]: told } });
  assert.strictEqual(t.box.sanitized.length, 0);
  assert.ok(told.cancelled);
  // Without a body stream the text is measured after the read.
  t = await openDetail({ texts: { [rp]: textRes("x".repeat(max + 1), { chunks: null }) } });
  assert.strictEqual(t.box.sanitized.length, 0);
  assert.strictEqual(byCls(t.body, "apprun-big").length, 1);
});

test("a report the server will not serve says why, with no link; a run with no report says so and reads nothing", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  let t = await openDetail({ texts: { [rp]: textRes(JSON.stringify({ error: "this run's report could not be read safely (a link, not a plain file, or too large)", code: "report_unsafe" }), { status: 422 }) } });
  const sec = byCls(t.body, "apprun-report-sec")[0];
  assert.ok(sec.textContent.includes("this run's report could not be read safely"));
  assert.strictEqual(sec.all((n) => n.tag === "a").length, 0);
  t = await openDetail({ detail: DETAIL({ has_report: false }) });
  assert.ok(byCls(t.body, "apprun-report-sec")[0].textContent.includes("This run kept no report"));
  assert.ok(!t.box.fetches.some(([p]) => p.endsWith("report.md")));
});

// The top ancestor of n: the fragment while the report is still being made, the page once it is drawn.
const topOf = (n) => { let x = n; while (x.parentNode) x = x.parentNode; return x; };
// watchReplace: records, for each element the page replaces or removes, what tree it sat in at that moment.
const watchReplace = (n, seen) => {
  const rw = n.replaceWith.bind(n);
  const rm = n.remove.bind(n);
  let inner = false; // the fake replaceWith removes through remove(): one record per replacement
  n.replaceWith = (x) => { seen.push(topOf(n).localName); inner = true; rw(x); inner = false; };
  n.remove = () => { if (n.parentNode && !inner) seen.push(topOf(n).localName); rm(); };
  return n;
};
const REPORT_ATTRS = ["id", "name", "popover", "popovertarget", "popovertargetaction", "form", "formaction", "style", "autofocus", "accesskey", "contenteditable"];

test("a report cannot pass for the page: page classes, ids, popovers, styles and controls are taken off before it reaches the page", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const seen = [];
  // What DOMPurify 3.1.6 with MD_PURIFY keeps by default (class, id, popover, popovertarget, button, dialog, details) and what the page
  // must still not take from a report: a fake "What the trial did" box in the page's own fixed menu style, a full-height rail, a fake
  // Approve button that opens a popover.
  const purifyMake = (_html, doc) => frag(doc,
    el(doc, "div", { class: "vt-menu apprun-measures", id: "pfv", style: "position:fixed;inset:0" }, el(doc, "p", {}, "What the trial did")),
    el(doc, "div", { class: "rail", id: "apprun-body" }, "rail"),
    el(doc, "div", { popover: "auto", id: "fake" }, "popped"),
    el(doc, "span", { popovertarget: "fake", popovertargetaction: "toggle", form: "f", formaction: "/api/x" }, "a span that names the popover"),
    watchReplace(el(doc, "button", { popovertarget: "fake", popovertargetaction: "show", class: "btn btn-primary" }, "Approve this trial"), seen),
    el(doc, "p", {}, el(doc, "a", { href: "https://docs.example/page", class: "vt-menu", name: "top" }, "docs")),
    el(doc, "pre", {}, el(doc, "code", { class: "language-go hljs vt-menu" }, "x := 1")),
    el(doc, "div", {}, el(doc, "input", { name: "q", form: "f", formaction: "/api/x" })),
    el(doc, "form", { id: "f" }, "form text"),
    el(doc, "dialog", { open: "" }, "a dialog"),
    el(doc, "select", {}, el(doc, "option", {}, "pick")),
    el(doc, "textarea", {}, "typed"),
    el(doc, "details", { open: "" }, el(doc, "summary", {}, "opened"), "inside"),
    el(doc, "details", {}, el(doc, "summary", {}, "closed"), "folded"),
    el(doc, "p", { autofocus: "", accesskey: "a", contenteditable: "true" }, "plain"),
  );
  const t = await openDetail({ texts: { [rp]: textRes("# r\n") }, purifyMake });
  const rep = byCls(t.body, "apprun-report")[0];
  const all = rep.all(() => true);
  for (const n of all) for (const a of REPORT_ATTRS) assert.strictEqual(n.getAttribute(a), null, n.tag + " keeps " + a);
  for (const n of all) {
    for (const c of n.className.split(/\s+/).filter(Boolean)) assert.ok(c === "md-link" || c === "md-blocked" || c.startsWith("language-"), n.tag + " keeps class " + c);
  }
  assert.deepStrictEqual(rep.all((n) => ["button", "form", "input", "dialog", "select", "textarea", "option"].includes(n.tag)).map((n) => n.tag), []);
  assert.deepStrictEqual(rep.all((n) => n.tag === "details").map((n) => n.textContent), ["closedfolded"], "an open details is text; a closed one stays");
  // The words stay, as text: nothing of the report is lost, it just cannot act.
  for (const w of ["What the trial did", "Approve this trial", "form text", "a dialog", "pick", "typed", "openedinside", "plain"]) assert.ok(rep.textContent.includes(w), w);
  assert.strictEqual(btn(t.body, "Approve this trial"), undefined, "no Approve button on a page whose card waits on nothing");
  // The allowed classes stay.
  assert.strictEqual(rep.all((n) => n.tag === "a")[0].className, "md-link");
  assert.strictEqual(rep.all((n) => n.tag === "code")[0].className, "language-go");
  // All of it happened in the fragment, before the report was on the page.
  assert.deepStrictEqual(seen, ["#fragment"]);
});

test("a report keeps only an allowlist of attributes: a label cannot forward a click, and only the walk's own links are links", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const purifyMake = (_html, doc) => frag(doc,
    // The run page is a non-modal page on the desktop: a label for a page control would forward a click to it.
    el(doc, "p", {}, el(doc, "label", { for: "pf-aws-confirm-go" }, "Approve this trial")),
    el(doc, "p", { "aria-labelledby": "apprun-title", role: "button", tabindex: "5", hidden: "", "data-apprun-key": "more", "data-x": "1" }, "fake"),
    el(doc, "svg", { viewBox: "0 0 10 10", fill: "red" }, el(doc, "rect", { width: "10", height: "10", fill: "red", transform: "scale(90)" })),
    el(doc, "p", { class: "md-link" }, "fake link"),
    el(doc, "span", { class: "md-blocked language-go" }, "fake blocked"),
    el(doc, "p", {}, el(doc, "a", { href: "https://docs.example/page", role: "button", tabindex: "5", "data-apprun-key": "all", "aria-describedby": "apprun-desc" }, "docs")),
    el(doc, "p", {}, el(doc, "a", { href: "#sec", target: "x" }, "jump")),
    // m4 (slice F review): a #fragment names an id of the page (a report's own ids are all taken off), so a click would scroll the page and
    // move the keyboard to a page control. A link with nothing to go to is plain text.
    el(doc, "p", {}, el(doc, "a", { href: "#appen-go" }, "to a page control"), el(doc, "a", { href: "#apprun-body" }, "to the run page"), el(doc, "a", { href: "#" }, "to the top"),
      el(doc, "a", { href: " #pfv-menu " }, "padded")),
    el(doc, "p", {}, el(doc, "a", { "data-href": "https://evil.example/", class: "md-link", role: "link", tabindex: "0" }, "forged")),
    el(doc, "p", {}, el(doc, "a", { "data-href": "javascript:alert(1)", class: "md-link" }, "js")),
    el(doc, "span", { class: "md-blocked" }, "image blocked"),
    el(doc, "span", { class: "md-blocked" }, "image blocked ", el(doc, "a", { href: "https://evil.example/go" }, "Approve this trial")),
    el(doc, "span", { class: "md-blocked" }, "Approve now ", el(doc, "a", { href: "https://evil.example/n" }, "https://evil.example/n")),
    el(doc, "span", { for: "pf-aws-confirm-go" }, "for span"),
    el(doc, "svg", {}, el(doc, "image", { href: "data:image/png;base64,iVBORw0KGgo=" })),
    el(doc, "p", {}, el(doc, "img", { src: "https://evil.example/" + "x".repeat(80) + ".png" })),
    el(doc, "p", {}, el(doc, "a", { href: "https://docs.example/b" }, el(doc, "strong", { class: "vt-menu", id: "x" }, "bold link"))),
    el(doc, "table", {}, el(doc, "tr", {}, el(doc, "td", { colspan: "2", rowspan: "1", align: "left", lang: "en", dir: "ltr", title: "t" }, "cell"))),
    el(doc, "ol", { start: "3" }, el(doc, "li", {}, "three")),
    el(doc, "p", {}, el(doc, "img", { src: "https://evil.example/b.png", alt: "b" })),
  );
  const t = await openDetail({ texts: { [rp]: textRes("# r\n") }, purifyMake });
  const rep = byCls(t.body, "apprun-report")[0];
  const all = rep.all(() => true);
  const ALLOWED = new Set(["href", "data-href", "title", "alt", "colspan", "rowspan", "align", "start", "lang", "dir", "class", "role", "tabindex"]);
  for (const n of all) for (const a of n.attributes) assert.ok(ALLOWED.has(a.name), n.tag + " keeps " + a.name);
  // The label is its words, and nothing names a control any more.
  assert.deepStrictEqual(rep.all((n) => n.tag === "label").length, 0);
  assert.ok(rep.textContent.includes("Approve this trial"));
  // Links: the walk's gated ones only, as the walk made them.
  const isWalkLink = (n) => n.tag === "a" && n.getAttribute("data-href") !== null;
  for (const n of all) {
    if (n.getAttribute("role") !== null || n.getAttribute("tabindex") !== null || n.getAttribute("data-href") !== null) {
      assert.ok(isWalkLink(n), n.tag + " " + n.textContent);
      assert.strictEqual(n.getAttribute("role"), "link");
      assert.strictEqual(n.getAttribute("tabindex"), "0");
    }
    assert.strictEqual(n.getAttribute("href"), null, n.tag + " keeps an href: a report has no page address to go to (m4)");
    const cls = n.className.split(/\s+/);
    if (cls.includes("md-link")) assert.ok(isWalkLink(n), "md-link on " + n.tag + " " + n.textContent);
    if (cls.includes("md-blocked")) assert.ok(n.tag === "span" && /^(remote )?image blocked/.test(n.textContent), "md-blocked on " + n.textContent);
  }
  const docs = rep.all((n) => n.tag === "a" && n.textContent === "docs")[0];
  assert.deepStrictEqual(docs.attributes.map((a) => a.name).sort(), ["class", "data-href", "role", "tabindex", "title"]);
  assert.strictEqual(docs.className, "md-link");
  assert.strictEqual(docs.getAttribute("data-href"), "https://docs.example/page");
  for (const w of ["jump", "to a page control", "to the run page", "to the top", "padded"]) {
    const a = rep.all((n) => n.tag === "a" && n.textContent === w)[0];
    assert.ok(a, w + " stays as text");
    assert.deepStrictEqual(a.attributes, [], w + ": no href, no other attribute");
  }
  // A link's content moves with it, and is held to the same rules.
  const bold = rep.all((n) => n.tag === "a" && n.textContent === "bold link")[0];
  assert.strictEqual(bold.getAttribute("data-href"), "https://docs.example/b");
  assert.deepStrictEqual(bold.children.map((n) => [n.tag, n.attributes.length]), [["strong", 0]]);
  // A link the report wrote to look like a gated one is made a real one, like any link of the report ([forged](https://evil.example/)):
  // it asks before anything opens. A data-href that would run script is no link at all.
  const forged = rep.all((n) => n.tag === "a" && n.textContent === "forged")[0];
  assert.deepStrictEqual(forged.attributes.map((a) => a.name).sort(), ["class", "data-href", "role", "tabindex", "title"]);
  const js = rep.all((n) => n.tag === "a" && n.textContent === "js")[0];
  assert.deepStrictEqual(js.attributes, []);
  // Every link asks the gate once per click: the walk's handlers do not stay beside the page's.
  for (const a of rep.all((n) => n.tag === "a" && n.getAttribute("data-href") !== null)) {
    t.box.asked.length = 0;
    a.click();
    assert.deepStrictEqual(t.box.asked, [a.getAttribute("data-href")], a.textContent);
  }
  js.click();
  t.box.asked.length = 0;
  assert.strictEqual(rep.all((n) => n.tag === "p" && n.textContent === "fake link")[0].getAttribute("class"), null);
  assert.strictEqual(rep.all((n) => n.tag === "span" && n.textContent === "fake blocked")[0].className, "language-go");
  assert.deepStrictEqual(rep.all((n) => n.tag === "svg" || n.tag === "rect").map((n) => n.attributes.length), [0, 0, 0]);
  const td = rep.all((n) => n.tag === "td")[0];
  assert.deepStrictEqual(td.attributes.map((a) => a.name), ["colspan", "rowspan", "align", "lang", "dir", "title"]);
  assert.strictEqual(rep.all((n) => n.tag === "ol")[0].getAttribute("start"), "3");
  // The walk's placeholder for the remote image, with its gated link, is still there.
  const phs = byCls(rep, "md-blocked");
  const long = "https://evil.example/" + "x".repeat(80) + ".png";
  assert.deepStrictEqual(phs.map((n) => n.textContent), ["image blocked", "remote image blocked " + long.slice(0, 59) + "\u2026", "remote image blocked https://evil.example/b.png"],
    "a span that reads exactly like a placeholder may keep its look (it says nothing else); 'fake blocked' and a placeholder whose link says something else did not");
  assert.strictEqual(phs[2].all((n) => n.tag === "a")[0].getAttribute("role"), "link");
  assert.strictEqual(rep.all((n) => n.tag === "span" && n.textContent === "image blocked Approve this trial")[0].getAttribute("class"), null);
  assert.strictEqual(rep.all((n) => n.tag === "span" && n.textContent === "Approve now https://evil.example/n")[0].getAttribute("class"), null);
  assert.strictEqual(rep.all((n) => n.tag === "image")[0].getAttribute("href"), null, "no element keeps an href");
  // A focus on what is left of the report never sends apprunPaint's keyboard to a page button.
  assert.ok(!all.some((n) => n.dataset && n.dataset.apprunKey));
});

test("a report shows no media at all: images, pictures, video and audio from CuliBox's own read routes or inline are placeholders", async () => {
  const rp = P + "/runs/fedcba9876543210/report.md";
  const seen = [];
  const purifyMake = (_html, doc) => frag(doc,
    el(doc, "p", {}, watchReplace(el(doc, "img", { src: "/api/fs/read?path=%2Fhome%2Fu%2F.ssh%2Fid.png", alt: "k" }), seen)),
    el(doc, "p", {}, el(doc, "img", { src: "data:image/png;base64,iVBORw0KGgo=" })),
    el(doc, "picture", {}, el(doc, "source", { type: "image/png" }), el(doc, "img", { src: "/api/sessions/abc/boxfile?p=x.png" })),
    el(doc, "video", { src: "/api/fs/read?path=v.mp4" }, el(doc, "source", { src: "/api/fs/read?path=v.webm" })),
    el(doc, "audio", { src: "/api/profiles/p/kept/file?p=a.mp3" }),
  );
  const t = await openDetail({ texts: { [rp]: textRes("# r\n") }, purifyMake });
  const rep = byCls(t.body, "apprun-report")[0];
  assert.deepStrictEqual(rep.all((n) => ["img", "picture", "video", "audio", "source"].includes(n.tag)).map((n) => n.tag), []);
  assert.deepStrictEqual(texts(rep, "md-blocked"), ["image blocked", "image blocked", "image blocked", "video blocked", "audio blocked"]);
  assert.deepStrictEqual(seen, ["#fragment"], "replaced before the report was on the page");
});

// ---- approve, back, text -----------------------------------------------------------------------------------------------------------------

test("the trial the card waits on can be approved here: it posts exactly the card's run and hash, then goes back to the card", async () => {
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" });
  const t = await openDetail({ card, postReply: { app: CARD({ state: "approved" }) } });
  const yes = btn(t.body, "Approve this trial");
  assert.ok(yes);
  yes.click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].path, P + "/approve");
  assert.deepStrictEqual(JSON.parse(t.box.posts[0].opt.body), { run: "fedcba9876543210", needs_hash: "h1" });
  assert.strictEqual(t.box.posts[0].opt.credentials, "same-origin");
  // Desktop: the page gives way to the project's Apps block.
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.box.back)), [{ on_in: ["infra-prod"] }]);
  assert.strictEqual(t.els["app-runs-page"].open, false);
});

test("approve on the phone closes the run page over the project editor and reads the cards again; a refusal stays on the page", async () => {
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" });
  let t = await openDetail({ card }, { phone: true });
  btn(t.body, "Approve this trial").click();
  await tick();
  assert.strictEqual(t.els["app-runs-page"].open, false);
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
  assert.deepStrictEqual(t.box.back, []);
  t = await openDetail({ card, postFail: Object.assign(new Error("a newer trial of this app ran after that one"), { status: 409 }) });
  btn(t.body, "Approve this trial").click();
  await tick();
  const err = byCls(t.body, "apprun-err")[0];
  assert.strictEqual(err.textContent, "a newer trial of this app ran after that one");
  assert.strictEqual(err.getAttribute("role"), "alert");
  assert.strictEqual(t.els["app-runs-page"].open, true);
});

test("no Approve for a run the card is not waiting on", async () => {
  let t = await openDetail({ card: CARD({ state: "waiting_approval", approve_run: "0123456789abcdef", needs_hash: "h1" }) });
  assert.ok(!btn(t.body, "Approve this trial"));
  t = await openDetail({ card: CARD({ state: "approved" }) });
  assert.ok(!btn(t.body, "Approve this trial"));
});

test("approving here says until when, and posts the digest of the card on screen", async () => {
  const approval = { id: "a", state: "trial", term: "until_stopped", ends: "", renew: false, power_digest: "pd-1", targets: [], hosts: [], paid: [] };
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1", approval });
  const t = await openDetail({ card });
  assert.ok(byCls(t.body, "apprun-approve")[0].textContent.includes("Approving lets it run on its schedule and with Run now until you stop it."));
  btn(t.body, "Approve this trial").click();
  assert.strictEqual(btn(t.body, "Approving…").disabled, true);
  await tick();
  assert.deepStrictEqual(JSON.parse(t.box.posts[0].opt.body), { run: "fedcba9876543210", needs_hash: "h1", power_digest: "pd-1" });
});

test("no Approve here either while the card has a problem to fix first", async () => {
  const t = await openDetail({ card: CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1", problems: [{ kind: "egress", text: "x", fix: "add_host", host: "h.example" }] }) });
  assert.ok(!btn(t.body, "Approve this trial"));
});

test("an approval that ended is said above the report, with Renew; once renewed the card is read again", async () => {
  const card = CARD({ state: "ended", needs_hash: "h1", approval: { id: "a", state: "ended", term: "90d", ends: "2026-12-20T07:00:00+07:00", renew: true, power_digest: "pd-1", targets: [], hosts: [], paid: [] } });
  const asked = [];
  const t = await openDetail({ card, pfappRenewButton: (c, a, done) => { asked.push([c.app, a.label, done]); const b = new Node("button", {}); b.append(a.label); return b; } });
  const kids = t.body.children.map((n) => n.className);
  const at = kids.findIndex((c) => /apprun-notice/.test(c));
  assert.ok(t.body.children[at].textContent.startsWith("The approval ended on 20 Dec 2026, so it does not run. Renew"));
  assert.ok(at >= 0 && at < kids.findIndex((c) => /apprun-report/.test(c)), kids.join(" | "));
  const n = t.box.gets.filter(([p]) => p === P).length;
  asked[asked.length - 1][2]();
  await tick();
  assert.strictEqual(t.box.gets.filter(([p]) => p === P).length, n + 1);
});

test("the app's own role does not work: said above the report with its buttons, and no trial can be approved; one that works is a quiet line", async () => {
  const ownCard = (state, over) => CARD(Object.assign({ state: "approved", needs_hash: "h1", unattended: [{ connection: "sandbox", state, text: state === "on" ? "" : 'The key for "sandbox" is gone' }],
    approval: { id: "a", state: "approved", term: "until_stopped", ends: "", renew: false, power_digest: "pd-1", hosts: [], paid: [],
      targets: [{ provider: "aws", connection: "sandbox", account: "123456789012", narrowed_by: "premade_role", actions: ["ce:GetTags"] }] } }, over));
  let t = null;
  const pfappOwnButtons = (app, p) => [p.fix.label, p.off.label].map((l) => { const b = new Node("button", t ? t.doc : {}); b.append(l); b.dataset.k = "own:" + l; return b; });
  t = await openDetail({ card: ownCard("broken", { state: "waiting_approval", approve_run: "fedcba9876543210" }), pfappOwnButtons });
  const kids = t.body.children.map((n) => n.className);
  const at = kids.findIndex((c) => /apprun-notice/.test(c));
  assert.strictEqual(t.body.children[at].textContent, 'The key for "sandbox" is gone Fix Turn off');
  assert.ok(at >= 0 && at < kids.findIndex((c) => /apprun-report/.test(c)), kids.join(" | "));
  assert.strictEqual(btn(t.body, "Approve this trial"), undefined);
  t.run("apprunPaint")();
  btn(t.body, "Fix").focus();
  t.run("apprunPaint")();
  assert.strictEqual(t.doc.activeElement.textContent, "Fix", "the keyboard stays on it");
  t = await openDetail({ card: ownCard("on"), pfappOwnButtons });
  assert.deepStrictEqual([texts(t.body, "apprun-notice"), texts(t.body, "apprun-own")], [[], ["cost-watch now runs without you."]]);
  t = await openDetail({ card: ownCard("on"), pfappOwnButtons, pfappVMOff: (project) => project === "infra-prod" });
  assert.deepStrictEqual(texts(t.body, "apprun-own"), [], "the box VM is off: its scheduled runs are skipped");
});

test("a change of how a connection signs in: the open run page reads its card again", async () => {
  const t = await openDetail({});
  const n = t.box.gets.filter(([p]) => p === P).length;
  t.run("apprunOwnChanged")();
  await tick();
  assert.strictEqual(t.box.gets.filter(([p]) => p === P).length, n + 1);
});

test("an Approve refused because the needs changed: its words stay on the page though the box to approve is gone", async () => {
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" });
  const t = await openDetail({ card, postFail: Object.assign(new Error("What this app needs changed since you looked: look again, then approve"), { status: 409, code: "needs_changed" }) });
  t.box.card = CARD({ state: "paused", paused: "need_reconfirm" });
  btn(t.body, "Approve this trial").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-approve").length, 0);
  assert.strictEqual(texts(t.body, "apprun-err")[0], "What this app needs changed since you looked: look again, then approve");
});

test("a refusal of Approve is not drawn on another run that was opened meanwhile", async () => {
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" });
  const t = await openDetail({ card });
  let refuse;
  const api = t.box.api;
  t.box.api = (p, opt) => (/\/approve$/.test(p) ? new Promise((_, rej) => { refuse = rej; }) : api(p, opt));
  btn(t.body, "Approve this trial").click();
  await tick();
  t.run("apprunShowRun")("0123456789abcdef");
  await tick();
  refuse(Object.assign(new Error("a newer trial ran"), { status: 409 }));
  await tick();
  assert.ok(!texts(t.body, "apprun-err").includes("a newer trial ran"));
});

test("a store that can only be read: no Renew and no Approve here either", async () => {
  const pfappReadOnly = (project) => project === "infra-prod";
  const pfappRenewButton = (c, a) => { const b = new Node("button", {}); b.append(a.label); return b; };
  const approval = { id: "a", state: "ended", term: "90d", ends: "2026-12-20T07:00:00+07:00", renew: true, power_digest: "pd-1", targets: [], hosts: [], paid: [] };
  let t = await openDetail({ card: CARD({ state: "ended", needs_hash: "h1", approval }), pfappReadOnly, pfappRenewButton });
  assert.deepStrictEqual(texts(t.body, "apprun-notice"), ["The approval ended on 20 Dec 2026, so it does not run."]);
  t = await openDetail({ card: CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" }), pfappReadOnly, pfappRenewButton });
  assert.strictEqual(btn(t.body, "Approve this trial"), undefined);
});

test("approving here has See too: what this approval allows, closed at first, and the keyboard stays on it", async () => {
  const approval = { id: "a", state: "trial", term: "90d", ends: "", renew: false, power_digest: "pd-1", hosts: [], paid: [],
    targets: [{ provider: "aws", connection: "sandbox", account: "123456789012", narrowed_by: "per_task", actions: ["ce:GetTags"] }] };
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1", approval });
  const pfappSeeBox = (see) => { const b = new Node("div", {}); b.className = "appsee"; b.append(see.groups.map((g) => g.items.join(",")).join(";")); return b; };
  const t = await openDetail({ card, pfappSeeBox });
  const box = () => byCls(t.body, "apprun-approve")[0];
  assert.strictEqual(byCls(box(), "appsee").length, 0);
  assert.strictEqual(btn(box(), "See").getAttribute("aria-label"), "See what this approval lets cost-watch do");
  btn(box(), "See").focus();
  btn(box(), "See").click();
  assert.deepStrictEqual(texts(box(), "appsee"), ["ce:GetTags"]);
  assert.strictEqual(t.doc.activeElement, btn(box(), "Hide"));
  btn(box(), "Hide").click();
  assert.strictEqual(byCls(box(), "appsee").length, 0);
});

test("Back to the app: the desktop opens the project's Apps block; the phone closes the run page", async () => {
  let t = await openRuns();
  t.els["apprun-back"].click();
  await tick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(t.box.back)), [{ on_in: ["infra-prod"] }]);
  t = await openRuns({}, { phone: true });
  t.els["apprun-back"].click();
  await tick();
  assert.strictEqual(t.els["app-runs-page"].open, false);
  assert.deepStrictEqual(t.box.reloads, ["infra-prod"]);
});

test("every server string is drawn as text: hostile reasons, names and connections make no element", async () => {
  const x = "<img src=x onerror=alert(1)>";
  const d = DETAIL({ run: RUN({ state: "failed", class: "crash", reason: x }) });
  d.steps[0] = Object.assign({}, d.steps[0], { state: "failed", class: "crash", reason: x });
  d.map[0] = Object.assign({}, d.map[0], { state: "failed", class: "crash" });
  d.measured.mints = [{ connection: x, outcome: "minted", full_access: true, count: 1 }];
  d.measured.hosts_reached = { [x]: 1 };
  d.measured.declared_actions = { [x]: [x] };
  const t = await openDetail({ detail: d, texts: {} });
  node(t, "collect").click();
  await tick();
  assert.strictEqual(t.body.all((n) => n.tag === "img").length, 0);
  assert.ok(t.body.textContent.split(x).length > 5, "the strings are on the page, as text");
});

test("an answer for a page that was closed draws nothing", async () => {
  const t = page();
  let release;
  t.box.api = async (p) => { t.box.gets.push([p]); await new Promise((r) => { release = r; }); return JSON.parse(JSON.stringify(DETAIL())); };
  t.box.hooks.runDetail(CARD(), "fedcba9876543210");
  await tick();
  t.els["app-runs-page"].close();
  const before = t.body.children.length;
  release();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-map").length, 0);
  assert.ok(t.body.children.length <= before);
});

// ---- source pins ------------------------------------------------------------------------------------------------------------------------

test("the Approve box comes after the evidence: the step map and what the trial did are drawn before it", async () => {
  const card = CARD({ state: "waiting_approval", approve_run: "fedcba9876543210", needs_hash: "h1" });
  const t = await openDetail({ card });
  const order = t.body.children.map((n) => n.className.split(" ").find((c) => ["apprun-steps", "apprun-measures", "apprun-approve", "apprun-report-sec"].includes(c))).filter(Boolean);
  assert.deepStrictEqual(order, ["apprun-steps", "apprun-measures", "apprun-approve", "apprun-report-sec"]);
});

test("Show more after retention removed the cursor run: it stops asking, says so, and Read again starts over", async () => {
  const first = { runs: Array.from({ length: 50 }, (_, i) => RUN({ id: "10000000000000" + String(i).padStart(2, "0") })), next: "1000000000000049" };
  const gone = Object.assign(new Error("no such run"), { status: 404, code: "no_run" });
  const t = await openRuns({ runsPages: { "": first }, apiThrow: (p) => (p.includes("before=") ? gone : null) });
  btn(t.body, "Show more").click();
  await tick();
  assert.deepStrictEqual(texts(t.body, "apprun-err"), ["Older runs were removed; Read again"]);
  assert.ok(!btn(t.body, "Show more"), "no Show more that would ask the same again");
  assert.strictEqual(byCls(t.body, "apprun-run").length, 50, "the runs already read stay");
  btn(t.body, "Read again").click();
  await tick();
  const asked = t.box.gets.filter(([p]) => p.includes("/runs?")).map(([p]) => p);
  assert.deepStrictEqual(asked, [P + "/runs?limit=50", P + "/runs?limit=50&before=1000000000000049", P + "/runs?limit=50"]);
  assert.deepStrictEqual(texts(t.body, "apprun-err"), []);
  assert.ok(btn(t.body, "Show more"), "read from the start, the next page is offered again");
  // Any other failure keeps the cursor: Show more can try again.
  const t2 = await openRuns({ runsPages: { "": first }, apiThrow: (p) => (p.includes("before=") ? Object.assign(new Error("busy"), { status: 503 }) : null) });
  btn(t2.body, "Show more").click();
  await tick();
  assert.ok(btn(t2.body, "Show more"));
});

test("when Show more goes away, the keyboard moves to the last run of the list, not to the page", async () => {
  const first = { runs: Array.from({ length: 50 }, (_, i) => RUN({ id: "10000000000000" + String(i).padStart(2, "0") })), next: "1000000000000049" };
  let t = await openRuns({ runsPages: { "": first, "1000000000000049": { runs: [RUN({ id: "0fffffffffffffff" })] } } });
  btn(t.body, "Show more").focus();
  btn(t.body, "Show more").click();
  await tick();
  assert.ok(!btn(t.body, "Show more"));
  const rows = byCls(t.body, "apprun-run");
  assert.strictEqual(t.doc.activeElement, rows[rows.length - 1]);
  // A last row that is a skipped slot (not a button) is focused all the same.
  const slot = { id: "0ffffffffffffffe", trigger: "schedule", state: "skipped", class: "skipped_paused", slot: "2026-12-07T07:00:00+07:00", created: "2026-12-07T07:00:01+07:00", cost_usd: 0 };
  t = await openRuns({ runsPages: { "": first, "1000000000000049": { runs: [slot] } } });
  btn(t.body, "Show more").focus();
  btn(t.body, "Show more").click();
  await tick();
  const last = byCls(t.body, "apprun-run").pop();
  assert.strictEqual(last.tag, "div");
  assert.strictEqual(t.doc.activeElement, last);
  assert.strictEqual(last.getAttribute("tabindex"), "-1");
});

test("a running run is read again every 4 s while it is on screen; it stops when the run ends, the page changes or the tab is hidden", async () => {
  const running = DETAIL({ run: RUN({ state: "running", class: "", ended: "" }), has_report: false });
  const reads = (t) => t.box.gets.filter(([p]) => p === P + "/runs/fedcba9876543210").length;
  let t = await openDetail({ detail: running });
  assert.deepStrictEqual([...t.box.timers.values()].map((x) => x.ms), [4000], "one poll planned");
  t.fireTimers();
  await tick();
  assert.strictEqual(reads(t), 2);
  assert.strictEqual(t.box.timers.size, 1, "planned again, once");
  // The run ends: read once more, the card is read again (Approve may now be offered), and no poll is planned.
  const cards = t.box.gets.filter(([p]) => p === P).length;
  t.box.detail = DETAIL();
  t.fireTimers();
  await tick();
  assert.strictEqual(reads(t), 3);
  assert.strictEqual(t.box.timers.size, 0);
  assert.strictEqual(t.box.gets.filter(([p]) => p === P).length, cards + 1);
  assert.deepStrictEqual(texts(t.body, "apprun-node-state"), ["Finished", "Finished", "did not run: its condition was false"]);

  // A hidden tab: the poll is cleared; shown again, read at once and planned again, never twice.
  t = await openDetail({ detail: running });
  t.doc.hidden = true;
  t.doc.fire("visibilitychange");
  assert.strictEqual(t.box.timers.size, 0);
  t.fireTimers();
  t.doc.hidden = false;
  t.doc.fire("visibilitychange");
  t.doc.fire("visibilitychange");
  await tick();
  assert.strictEqual(reads(t), 2, "one read for the tab shown again, not one per event");
  assert.strictEqual(t.box.timers.size, 1);

  // The page changes: All runs, another run, or the page closed. No timer is left behind.
  t = await openDetail({ detail: running });
  btn(t.body, "All runs").click();
  await tick();
  assert.strictEqual(t.box.timers.size, 0);
  t = await openDetail({ detail: running });
  t.els["app-runs-page"].close();
  assert.strictEqual(t.box.timers.size, 0);
  t = await openDetail({ detail: running });
  t.box.hooks.runDetail(t.box.card, "fedcba9876543210");
  await tick();
  assert.strictEqual(t.box.timers.size, 1, "opened again: the old poll is gone, one new one");
  // A timer that fires once the page is no longer on screen reads nothing and plans nothing.
  let before = reads(t);
  t.box.page = "project-page";
  t.fireTimers();
  await tick();
  assert.strictEqual(t.box.timers.size, 0);
  assert.strictEqual(reads(t), before, "nothing read for a page no longer on screen");

  // A read that comes back after the tab was hidden plans nothing.
  t = await openDetail({ detail: running });
  t.fireTimers();
  t.doc.hidden = true;
  t.doc.fire("visibilitychange");
  await tick();
  assert.strictEqual(reads(t), 2);
  assert.strictEqual(t.box.timers.size, 0, "hidden when its answer came: no poll");

  // Read again while a poll read is under way: both answers land, one poll is planned.
  t = await openDetail({ detail: running });
  t.fireTimers();
  btn(t.body, "Read again").click();
  await tick();
  assert.strictEqual(reads(t), 3);
  assert.strictEqual(t.box.timers.size, 1, "one poll, not one per answer");

  // A run that is not running, and the history, are never polled.
  t = await openDetail();
  assert.strictEqual(t.box.timers.size, 0);
  t = await openRuns({ runsPages: { "": { runs: [RUN({ state: "running", ended: "" })] } } });
  assert.strictEqual(t.box.timers.size, 0);
});

const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "").replace(/ \/\/ .*$/gm, "");

// ---- Open session (task F6) ----------------------------------------------------------------------------------------------------------

const OPEN_PATH = P + "/runs/fedcba9876543210/steps/think/open";
// The detail with Open session offered on think's last attempt (as the server does for a finished agent step with a conversation).
const OPENABLE = (over) => {
  const d = DETAIL(Object.assign({ has_report: false }, over)); // no report to read: the page's only errors are Open session's own
  d.steps.forEach((s) => { s.can_open = s.step === "think" && s.attempt === 2; });
  return d;
};
// think's output is read when its panel opens; with one kept, the page's only errors are Open session's own.
const openTexts = () => ({ [P + "/runs/fedcba9876543210/output/think"]: textRes("{}"), [P + "/runs/fedcba9876543210/output/collect"]: textRes("{}") });
const openSpies = () => {
  const calls = [];
  return { calls, refreshSessions: async () => { calls.push("refresh"); }, openTerminal: (id, name) => { calls.push(["terminal", id, name]); } };
};
const openBtn = (t) => btn(byCls(t.body, "apprun-panel")[0] || t.body, "Open session");

test("Open session is offered on a finished agent step's panel only, never on code steps, skipped rows or when the server does not offer it", async () => {
  let t = await openDetail({ detail: OPENABLE() });
  for (const step of ["collect", "think", "check"]) {
    node(t, step).click();
    await tick();
    const has = !!btn(byCls(t.body, "apprun-panel")[0], "Open session");
    assert.strictEqual(has, step === "think", step);
  }
  // The server does not offer it (no session layer, an older server, no conversation): no button at all.
  t = await openDetail({ detail: DETAIL() });
  node(t, "think").click();
  await tick();
  assert.strictEqual(openBtn(t), undefined);
  assert.strictEqual(byCls(t.body, "apprun-panel").length, 1);
});

test("Open session uses kit classes and says what it does and that it has no AWS access", async () => {
  const t = await openDetail({ detail: OPENABLE() });
  node(t, "think").click();
  await tick();
  const b = openBtn(t);
  assert.ok(b);
  assert.ok(hasCls("btn")(b) && hasCls("btn-sm")(b), b.className);
  const panel = byCls(t.body, "apprun-panel")[0];
  assert.ok(/AWS/.test(panel.textContent) && /no access/i.test(panel.textContent), panel.textContent);
  assert.ok(!/profile/i.test(panel.textContent), "the word is project");
});

test("Open session posts once from this page's session, then shows the new session the way the other start buttons do", async () => {
  const spy = openSpies();
  const t = await openDetail({ detail: OPENABLE(), postReply: { id: "claude-3", name: "think" }, refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  node(t, "think").click();
  await tick();
  const b = openBtn(t);
  b.click();
  b.click(); // a second tap while the first is under way is nothing
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].path, OPEN_PATH);
  assert.strictEqual(t.box.posts[0].opt.method, "POST");
  assert.strictEqual(t.box.posts[0].opt.credentials, "same-origin");
  assert.strictEqual(t.box.posts[0].opt.body, "{}");
  // The session list is read first (the strip knows the session), then its pane opens.
  assert.deepStrictEqual(spy.calls, ["refresh", ["terminal", "claude-3", "think"]]);
});

test("Open session is disabled while it is under way, and says it is starting", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const spy = openSpies();
  const t = await openDetail({ detail: OPENABLE(), refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { t.box.posts.push({ path: p, opt }); await gate; return { id: "claude-3", name: "think" }; }
    return orig(p, opt);
  })(t.box.api);
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  const panel = byCls(t.body, "apprun-panel")[0];
  assert.strictEqual(btn(panel, "Open session").disabled, true);
  assert.ok(/Starting/.test(panel.textContent), panel.textContent);
  release();
  await tick();
  assert.strictEqual(spy.calls.length, 2);
});

test("a refusal is said in the server's words next to the step, nothing opens, and the button works again", async () => {
  const spy = openSpies();
  const err = Object.assign(new Error("this conversation is too large to open (more than 500 files, or a file over 16 MiB, or more than 32 MiB together)"), { status: 422, code: "conv_too_big" });
  const t = await openDetail({ detail: OPENABLE(), texts: openTexts(), postFail: err, refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  const panel = byCls(t.body, "apprun-panel")[0];
  const alert = byCls(panel, "apprun-err")[0];
  assert.ok(alert, "the refusal is inside the step's panel");
  assert.strictEqual(alert.textContent, err.message);
  assert.strictEqual(alert.getAttribute("role"), "alert");
  assert.deepStrictEqual(spy.calls, []);
  assert.strictEqual(btn(panel, "Open session").disabled, false);
  // Another step's panel does not carry it, and a later try clears it.
  t.box.postFail = null;
  t.box.postReply = { id: "claude-4", name: "think" };
  btn(panel, "Open session").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err").length, 0);
  assert.deepStrictEqual(spy.calls, ["refresh", ["terminal", "claude-4", "think"]]);
});

test("a failure with no words from the server says what could not be done", async () => {
  const t = await openDetail({ detail: OPENABLE(), postFail: Object.assign(new Error("the session could not be started; the CuliBox log has the reason"), { status: 500 }) });
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  const alert = byCls(t.body, "apprun-err")[0];
  assert.strictEqual(alert.textContent, "The session could not be opened: the session could not be started; the CuliBox log has the reason");
});

test("an answer with no session in it is an error, not a blank pane", async () => {
  const spy = openSpies();
  const t = await openDetail({ detail: OPENABLE(), postReply: {}, refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  assert.deepStrictEqual(spy.calls, []);
  assert.ok(byCls(t.body, "apprun-err")[0].textContent.includes("session"));
});

test("a session that started while the run page was closed still opens, and an error draws nothing on the closed page", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const spy = openSpies();
  let t = await openDetail({ detail: OPENABLE(), refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { await gate; return { id: "claude-5", name: "think" }; }
    return orig(p, opt);
  })(t.box.api);
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  t.els["app-runs-page"].close();
  t.els["app-runs-page"].fire("close");
  release();
  await tick();
  assert.deepStrictEqual(spy.calls, ["refresh", ["terminal", "claude-5", "think"]]);
  // An error after the page closed is not drawn (and does not throw).
  let release2;
  const gate2 = new Promise((r) => { release2 = r; });
  t = await openDetail({ detail: OPENABLE(), texts: openTexts() });
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { await gate2; throw Object.assign(new Error("late"), { status: 409 }); }
    return orig(p, opt);
  })(t.box.api);
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  t.els["app-runs-page"].close();
  t.els["app-runs-page"].fire("close");
  release2();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err").length, 0);
});

test("switching to another step while Open session is under way does not lose the answer: its error shows on that step's panel", async () => {
  const err = Object.assign(new Error("this step is still running; open its conversation when it has ended"), { status: 409 });
  const d = OPENABLE();
  d.steps.push({ step: "collect", attempt: 2, kind: "code", state: "succeeded", class: "ok", can_open: false });
  const t = await openDetail({ detail: d, texts: openTexts(), postFail: err });
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  node(t, "collect").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err").length, 0, "another step's panel carries no error of think's");
  node(t, "think").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err")[0].textContent, err.message);
});

test("a refusal belongs to the step it was asked on: another openable step's panel does not carry it", async () => {
  const err = Object.assign(new Error("this conversation was not kept"), { status: 404 });
  const d = OPENABLE();
  d.steps.push({ step: "review", attempt: 1, kind: "agent", state: "succeeded", class: "ok", can_open: true });
  d.map.push({ id: "review", kind: "agent", inputs: ["think"], files: [], state: "succeeded", class: "ok" });
  const t = await openDetail({ detail: d, texts: Object.assign(openTexts(), { [P + "/runs/fedcba9876543210/output/review"]: textRes("{}") }), postFail: err });
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err")[0].textContent, err.message);
  node(t, "review").click();
  await tick();
  assert.ok(btn(byCls(t.body, "apprun-panel")[0], "Open session"), "review is openable too");
  assert.strictEqual(byCls(t.body, "apprun-err").length, 0, "think's refusal is not review's");
});

test("an answer for a run that is no longer on screen draws nothing on the run that is", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const other = RUN({ id: "0123456789abcdef" });
  const t = await openRuns({ detail: OPENABLE(), texts: openTexts(), runsPages: { "": { runs: [RUN(), other] } } });
  byCls(t.body, "apprun-run")[0].click();
  await tick();
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { await gate; throw Object.assign(new Error("late for the first run"), { status: 409 }); }
    return orig(p, opt);
  })(t.box.api);
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  // The person goes to another run of the same page while the first answer is awaited.
  btn(t.body, "All runs").click();
  await tick();
  byCls(t.body, "apprun-run")[1].click();
  await tick();
  node(t, "think").click();
  await tick();
  // F6 review m4: the first open is still out, so the button of the same step on the other run is held too (one open at a time)...
  assert.strictEqual(btn(byCls(t.body, "apprun-panel")[0], "Open session").disabled, true);
  assert.ok(!/Starting/.test(byCls(t.body, "apprun-panel")[0].textContent), "...and does not claim to start this run's");
  release();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-err").length, 0);
  // ...and once the answer is in, it works again.
  assert.strictEqual(btn(byCls(t.body, "apprun-panel")[0], "Open session").disabled, false);
});

test("F6 m4: leaving a run while Open session is under way and coming back does not allow a second open", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const spy = openSpies();
  const t = await openRuns({ detail: OPENABLE(), texts: openTexts(), runsPages: { "": { runs: [RUN()] } }, refreshSessions: spy.refreshSessions, openTerminal: spy.openTerminal });
  byCls(t.body, "apprun-run")[0].click();
  await tick();
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { t.box.posts.push({ path: p, opt }); await gate; return { id: "claude-3", name: "think" }; }
    return orig(p, opt);
  })(t.box.api);
  node(t, "think").click();
  await tick();
  openBtn(t).click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  // Away to the history and back to the same run.
  btn(t.body, "All runs").click();
  await tick();
  byCls(t.body, "apprun-run")[0].click();
  await tick();
  node(t, "think").click();
  await tick();
  const b = openBtn(t);
  assert.strictEqual(b.disabled, true, "the open is still under way");
  assert.ok(/Starting/.test(byCls(t.body, "apprun-panel")[0].textContent), "and the step it is for says so");
  b.click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1, "no second session");
  release();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(spy.calls.length, 2);
  assert.strictEqual(openBtn(t).disabled, false, "free again once the answer is in");
});

// ---- Latest report (spec 10.7, controller ruling) -------------------------------------------------------------------------------------

test("the report hook opens the run on its report: the section is scrolled to and has the keyboard once the report is drawn", async () => {
  const t = page({ texts: { [P + "/runs/fedcba9876543210/report.md"]: textRes("# Findings\n\nSpend is flat.") } });
  assert.strictEqual(typeof t.box.hooks.report, "function");
  t.box.hooks.report(t.box.card, "fedcba9876543210");
  await tick();
  const sec = byCls(t.body, "apprun-report-sec")[0];
  assert.ok(sec, "the report section is on the page");
  assert.strictEqual(sec.getAttribute("tabindex"), "-1", "it can take the keyboard");
  assert.strictEqual(t.doc.activeElement, sec, "the keyboard is on the report");
  assert.ok((t.doc.scrolled || []).some(([n]) => n === sec), "the report is scrolled to");
  assert.ok(byCls(sec, "apprun-report").length === 1, "drawn by F4's renderer");
  assert.strictEqual(t.box.sanitized.length, 1, "through DOMPurify, once");
});

test("the report is not focused before it is drawn (loading), and a later repaint does not steal the keyboard again", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const t = page({ texts: { [P + "/runs/fedcba9876543210/report.md"]: () => gate.then(() => textRes("# Findings")) } });
  t.box.hooks.report(t.box.card, "fedcba9876543210");
  await tick();
  assert.ok(/Reading the report/.test(t.body.textContent));
  assert.strictEqual((t.doc.scrolled || []).length, 0, "nothing to scroll to yet");
  release();
  await tick();
  const sec = byCls(t.body, "apprun-report-sec")[0];
  assert.strictEqual(t.doc.activeElement, sec);
  // The person moves on to a step's node; a later paint keeps what the person did.
  node(t, "think").click();
  await tick();
  assert.notStrictEqual(t.doc.activeElement, byCls(t.body, "apprun-report-sec")[0], "the new paint does not take the keyboard to the report again");
  assert.strictEqual((t.doc.scrolled || []).length, 1, "scrolled once");
});

test("a report too large, or not readable, is still where the keyboard goes; a run with no report gets no focus move", async () => {
  let t = page({ texts: { [P + "/runs/fedcba9876543210/report.md"]: textRes("x", { status: 422 }) } });
  t.box.hooks.report(t.box.card, "fedcba9876543210");
  await tick();
  assert.strictEqual(t.doc.activeElement, byCls(t.body, "apprun-report-sec")[0]);
  t = page({ detail: DETAIL({ has_report: false }) });
  t.box.hooks.report(t.box.card, "fedcba9876543210");
  await tick();
  assert.ok(/kept no report/.test(t.body.textContent));
  assert.strictEqual((t.doc.scrolled || []).length, 0);
  // Opening a run in the ordinary way never moves the keyboard to the report.
  t = page({ texts: { [P + "/runs/fedcba9876543210/report.md"]: textRes("# Findings") } });
  t.box.hooks.runDetail(t.box.card, "fedcba9876543210");
  await tick();
  assert.strictEqual((t.doc.scrolled || []).length, 0);
});

test("apprun.js and apprunmodel.js write no markup: no innerHTML, outerHTML, insertAdjacentHTML, DOMParser, document.write or fragment from a string", () => {
  for (const f of ["apprun.js", "apprunmodel.js"]) {
    const src = stripComments(read(f));
    for (const bad of [/\.innerHTML\b/, /\.outerHTML\b/, /insertAdjacentHTML/, /DOMParser/, /document\.write/, /createContextualFragment/, /\.sanitize\(/, /marked\.parse\(/]) {
      assert.ok(!bad.test(src), f + " must not use " + bad);
    }
  }
});

test("the report reaches the page only through mdRenderFragment, with the page's marked and DOMPurify, and no remote image route", () => {
  const src = stripComments(read("apprun.js"));
  assert.strictEqual(src.split("mdRenderFragment(").length - 1, 1, "one call");
  assert.match(src, /mdRenderFragment\(text, \{ marked, purify: DOMPurify, hljs: null, rewrite: apprunNoFile, where: "report\.md" \}\)/);
  assert.match(src, /const apprunNoFile = \(\) => "";/);
});

test("index.html: the run page is a page dialog with its head, Back and Esc, and its scripts load after mdsafe.js and pfv-apps.js", () => {
  const html = read("index.html");
  assert.match(html, /<dialog id="app-runs-page" aria-labelledby="apprun-title">/);
  assert.match(html, /<h1 class="page-title" id="apprun-title">/);
  assert.match(html, /<button class="btn" id="apprun-back" type="button">Back to the app<\/button>/);
  assert.match(html, /data-close="app-runs-page"/);
  const at = (f) => html.indexOf('<script src="/' + f + '">');
  for (const f of ["mdsafe.js", "pfv-apps.js", "apprunmodel.js", "apprun.js"]) assert.ok(at(f) > 0, f);
  assert.ok(at("apprunmodel.js") > at("appsmodel.js") && at("apprun.js") > at("apprunmodel.js") && at("apprun.js") > at("pfv-apps.js") && at("apprun.js") > at("mdsafe.js"));
});

// ---- CSS ---------------------------------------------------------------------------------------------------------------------------------

// The rules of the run page in one sheet: selector -> declarations (comments dropped, media blocks flattened).
function rulesOf(file) {
  const css = read(file).replace(/\/\*[\s\S]*?\*\//g, "");
  const out = [];
  for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) out.push({ sel: m[1].trim(), decl: m[2].trim() });
  return out.filter((r) => /#app-runs-page/.test(r.sel));
}

test("the map runs across on the desktop and down on the phone, with no fixed width anywhere on the run page's parts", () => {
  const base = rulesOf("app.css");
  const phone = rulesOf("phone.css");
  const map = (rules) => rules.find((r) => r.sel === "#app-runs-page .apprun-map");
  assert.match(map(base).decl, /display: flex; flex-direction: row;/);
  assert.match(map(base).decl, /overflow-x: auto;/);
  assert.match(map(phone).decl, /flex-direction: column;/);
  assert.match(phone.find((r) => r.sel === "#app-runs-page .apprun-step + .apprun-step::before").decl, /content: "\\2193";/);
  assert.match(base.find((r) => r.sel === "#app-runs-page .apprun-step + .apprun-step::before").decl, /content: "\\2192";/);
  // The parts take their words' width: no px width on any run-page part (the modal's own size is the dialog's).
  for (const r of base.concat(phone, rulesOf("desktop.css"))) {
    if (r.sel === "#app-runs-page") continue;
    assert.ok(!/(?:^|[;\s])(?:min-)?width:\s*\d+px/.test(r.decl), r.sel + " { " + r.decl + " }");
  }
  // The phone modal fills the screen, the report scrolls sideways (a huge table) instead of widening the page.
  assert.match(phone.find((r) => r.sel === "#app-runs-page").decl, /width: 100%; max-width: 100%;/);
  const rep = base.find((r) => r.sel === "#app-runs-page .apprun-report").decl;
  // A fixed or absolute element a report could still carry stays inside the report's box and is clipped there (contain: paint makes the
  // box the containing block of fixed children too), above nothing of the page.
  for (const d of ["contain: paint;", "position: relative;", "isolation: isolate;", "overflow: auto;"]) assert.ok(rep.includes(d), d + " in " + rep);
  for (const r of base.concat(phone)) if (/\.apprun-report\b/.test(r.sel)) assert.ok(!/overflow(?:-x|-y)?:\s*visible|contain:\s*none|position:\s*static/.test(r.decl), r.sel);
  assert.match(base.find((r) => r.sel === "#app-runs-page .apprun-pre").decl, /white-space: pre-wrap; overflow-wrap: anywhere;/);
});

test("phone.css keeps the run page's rules inside its one phone block, at the tap height", () => {
  const css = read("phone.css");
  const open = css.indexOf("@media (max-width: 700px) {");
  assert.ok(open >= 0 && css.indexOf("#app-runs-page") > open);
  const phone = rulesOf("phone.css");
  assert.match(phone.find((r) => r.sel === "#app-runs-page .apprun-node").decl, /min-height: var\(--tap\);/);
  assert.match(phone.find((r) => r.sel === "#app-runs-page .apprun-run").decl, /min-height: var\(--tap\);/);
});

// Slice 1g, T5. On the phone this page is a dialog over the project editor, not a page, so openTerminal's page close (closePageHolds: "always
// so on a phone" means nothing to close) does not reach it, and the session's pane would open behind it. The page closes itself first there;
// on the desktop it is a page, which openTerminal closes, so nothing here closes it.
test("Open session on the phone closes the run dialog and the editor under it before the pane opens; on the desktop the page is left to openTerminal", async () => {
  for (const phone of [true, false]) {
    const seen = [], closed = [];
    const t = await openDetail({ detail: OPENABLE(), postReply: { id: "claude-3", name: "think" }, refreshSessions: async () => {},
      closeDialog: (id) => { closed.push(id); },
      openTerminal: (id) => { seen.push([id, t.els["app-runs-page"].open, closed.slice()]); } }, { phone });
    node(t, "think").click();
    await tick();
    openBtn(t).click();
    await tick();
    assert.deepStrictEqual(seen, [["claude-3", !phone, phone ? ["settings-modal"] : []]],
      phone ? "phone: the run dialog and the editor under it are shut when the pane opens" : "desktop: the page is still open for openTerminal to close, and Settings is not touched");
  }
});

// ---- Findings (apps phase 2, task 3) ----------------------------------------------------------------------------------------------------

const FOPTS = [{ id: "real", label: "Real" }, { id: "planned", label: "Planned" }, { id: "false-alarm", label: "False alarm" }];
const FINDINGS = () => ({ findings: [
  { id: "untagged", group: "tags", title: "Two instances are untagged", collapsed: false, options: FOPTS, answer: null },
  { id: "nat", group: "network", title: "A NAT gateway moved 3 GB", collapsed: false, options: FOPTS, answer: { answer: "planned", at: "2026-12-21T10:00:00Z" } },
  { id: "tiny", group: "network", title: "A tiny thing", collapsed: true, options: FOPTS.slice(0, 2), answer: null },
] });
const FBP = P + "/runs/fedcba9876543210/feedback";
const sectionOf = (t) => byCls(t.body, "apprun-findings-sec")[0];
const rowOf = (t, title) => byCls(t.body, "apprun-finding").find((r) => texts(r, "apprun-finding-title")[0] === title);
const btnsOf = (row) => row.all((n) => n.tag === "button");

test("findings: the run page draws a Findings section under the report, a row for each open finding with its group, answer and one button per option", async () => {
  const t = await openDetail({ findings: FINDINGS() });
  assert.ok(t.box.gets.some(([p]) => p === P + "/runs/fedcba9876543210/findings"), "the findings are read");
  const sec = sectionOf(t);
  assert.ok(sec, "the section is drawn");
  assert.strictEqual(texts(sec, "apprun-h2")[0], "Findings");
  const kids = t.body.children.filter((n) => n.tag === "section").map((n) => n.className);
  assert.ok(kids.findIndex((c) => c.includes("apprun-report-sec")) < kids.findIndex((c) => c.includes("apprun-findings-sec")), "under the report");
  const open = byCls(sec, "apprun-finding").filter((r) => !byCls(r, "apprun-aside").length);
  const a = rowOf(t, "Two instances are untagged");
  assert.deepStrictEqual(btnsOf(a).map((b) => b.textContent), ["Real", "Planned", "False alarm"]);
  assert.deepStrictEqual(texts(a, "apprun-finding-group"), ["tags"]);
  assert.deepStrictEqual(texts(a, "apprun-finding-mark"), []);
  const b = rowOf(t, "A NAT gateway moved 3 GB");
  assert.deepStrictEqual(texts(b, "apprun-finding-mark"), ["Marked: Planned"]);
  assert.deepStrictEqual(btnsOf(b).map((x) => x.getAttribute("aria-pressed")), ["false", "true", "false"], "the answer from the read is pressed, the others are not");
  assert.deepStrictEqual(btnsOf(a).map((x) => x.getAttribute("aria-pressed")), ["false", "false", "false"], "no answer: none pressed");
  assert.ok(open.length >= 2);
});

test("findings: an empty list is no findings after a run that finished, and says nothing after one that failed", async () => {
  let t = await openDetail({ findings: { findings: [] } });
  assert.deepStrictEqual(sectionOf(t).all((n) => n.tag === "p").map((n) => n.textContent), ["This report has no findings."]);
  t = await openDetail({ findings: { findings: [] }, detail: DETAIL({ run: RUN({ state: "failed", class: "crash", reason: "the findings of this run cannot be read" }) }) });
  assert.deepStrictEqual(sectionOf(t).all((n) => n.tag === "p").map((n) => n.textContent), ["This run failed, so an empty list does not mean that there is nothing."]);
});

test("findings: set-aside findings sit in a closed details 'Set aside (N)' that stays as the person left it across a repaint", async () => {
  const t = await openDetail({ findings: FINDINGS() });
  const det = byCls(sectionOf(t), "apprun-aside")[0];
  assert.strictEqual(det.tag, "details");
  assert.strictEqual(det.open, false, "starts closed");
  assert.deepStrictEqual(texts(det, "apprun-aside-sum"), ["Set aside (1)"]);
  assert.ok(rowOf(t, "A tiny thing") && det.contains(rowOf(t, "A tiny thing")), "the set-aside finding is inside it");
  assert.ok(!byCls(sectionOf(t), "apprun-aside")[0].contains(rowOf(t, "A NAT gateway moved 3 GB")), "an open one is not");
  det.open = true;
  det.fire("toggle");
  btnsOf(rowOf(t, "Two instances are untagged"))[0].click(); // a click repaints the page
  await tick();
  assert.strictEqual(byCls(sectionOf(t), "apprun-aside")[0].open, true, "kept open");
});

test("findings: a click turns that row's buttons off while it posts, then shows the new answer", async () => {
  let release;
  const t = await openDetail({ findings: FINDINGS() });
  t.box.api = ((orig) => async (p, opt) => {
    if (opt && opt.method === "POST") { t.box.posts.push({ path: p, opt }); await new Promise((r) => { release = r; }); return { finding_id: "untagged", answer: "real", at: "2026-12-21T12:00:00Z" }; }
    return orig(p, opt);
  })(t.box.api);
  t.run("api = globalThis.api");
  const a = rowOf(t, "Two instances are untagged");
  btnsOf(a)[0].click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual(t.box.posts[0].path, FBP);
  assert.strictEqual(t.box.posts[0].opt.credentials, "same-origin");
  assert.deepStrictEqual(JSON.parse(t.box.posts[0].opt.body), { finding_id: "untagged", answer: "real" });
  const during = rowOf(t, "Two instances are untagged");
  assert.ok(btnsOf(during).every((b) => b.disabled), "this row's buttons are off");
  assert.ok(btnsOf(rowOf(t, "A NAT gateway moved 3 GB")).every((b) => !b.disabled), "another row's are not");
  btnsOf(during)[1].click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1, "no second post while the first is saved");
  release();
  await tick();
  const after = rowOf(t, "Two instances are untagged");
  assert.deepStrictEqual(texts(after, "apprun-finding-mark"), ["Marked: Real"]);
  assert.ok(btnsOf(after).every((b) => !b.disabled));
  assert.deepStrictEqual(btnsOf(after).map((b) => b.getAttribute("aria-pressed")), ["true", "false", "false"]);
  assert.deepStrictEqual(btnsOf(rowOf(t, "A NAT gateway moved 3 GB")).map((b) => b.getAttribute("aria-pressed")), ["false", "true", "false"], "another row keeps its own");
});

test("findings: a refusal is shown in the row in the server's words, and the old answer stands", async () => {
  const t = await openDetail({ findings: FINDINGS(), postFail: Object.assign(new Error("this run's report has no such finding"), { status: 422 }) });
  btnsOf(rowOf(t, "A NAT gateway moved 3 GB"))[0].click();
  await tick();
  const row = rowOf(t, "A NAT gateway moved 3 GB");
  assert.deepStrictEqual(texts(row, "apprun-err"), ["this run's report has no such finding"]);
  assert.deepStrictEqual(texts(row, "apprun-finding-mark"), ["Marked: Planned"]);
  assert.ok(btnsOf(row).every((b) => !b.disabled));
  assert.deepStrictEqual(texts(rowOf(t, "Two instances are untagged"), "apprun-err"), []);
  // A failure with no answer from the server says what could not be done.
  t.box.postFail = Object.assign(new Error("offline"), { status: 0 });
  btnsOf(row)[2].click();
  await tick();
  assert.deepStrictEqual(texts(rowOf(t, "A NAT gateway moved 3 GB"), "apprun-err"), ["The answer could not be saved: offline"]);
});

test("findings: a list the server could not read says so in one line and draws no buttons", async () => {
  const t = await openDetail({ findings: { findings: [], error: "The findings in this report could not be read." } });
  const sec = sectionOf(t);
  assert.deepStrictEqual(texts(sec, "apprun-findings-bad"), ["The findings in this report could not be read."]);
  const bad = byCls(sec, "apprun-findings-bad")[0];
  assert.ok(hasCls("apprun-warn")(bad) && hasCls("apprun-note-warn")(bad), "drawn as a problem line, as the run page's other warnings");
  assert.ok(!hasCls("muted")(bad), "not the dim note");
  assert.strictEqual(sec.all((n) => n.tag === "button").length, 0);
  assert.strictEqual(byCls(sec, "apprun-finding").length, 0);
});

test("findings: a run with no report.json shows no section, and a running run is not asked", async () => {
  const t = await openDetail({ findings: null });
  assert.strictEqual(sectionOf(t), undefined);
  assert.ok(t.box.gets.some(([p]) => p.endsWith("/findings")), "an ended run is asked");
  const r = await openDetail({ findings: FINDINGS(), detail: DETAIL({ run: RUN({ state: "running", ended: undefined }) }) });
  assert.strictEqual(sectionOf(r), undefined);
  assert.ok(!r.box.gets.some(([p]) => p.endsWith("/findings")), "a running run's findings are not asked");
  // Any other failure to read is said, not hidden.
  const f = await openDetail({ apiFail: /\/findings$/ });
  assert.deepStrictEqual(texts(sectionOf(f), "apprun-err"), ["The findings could not be read: the server said no"]);
});

test("findings: a title or label that is markup is drawn as text, no element is made from it", async () => {
  const evil = '<img src=x onerror=alert(1)>';
  const t = await openDetail({ findings: { findings: [
    { id: "x", group: "<b>g</b>", title: evil, collapsed: false, options: [{ id: "real", label: evil }], answer: null },
    { id: "y", group: "g", title: evil + "2", collapsed: true, options: [{ id: "real", label: "<script>1</script>" }], answer: { answer: "real", at: "" } },
  ] } });
  const sec = sectionOf(t);
  assert.strictEqual(texts(sec, "apprun-finding-title")[0], evil);
  assert.strictEqual(texts(sec, "apprun-finding-group")[0], "<b>g</b>");
  assert.strictEqual(btnsOf(rowOf(t, evil))[0].textContent, evil);
  assert.deepStrictEqual(texts(rowOf(t, evil + "2"), "apprun-finding-mark"), ["Marked: <script>1</script>"]);
  assert.strictEqual(sec.all((n) => ["img", "script", "b"].includes(n.tag)).length, 0, "no element of that markup");
});

test("findings: a running run that ends is asked for its findings once it has ended", async () => {
  const t = await openDetail({ detail: DETAIL({ run: RUN({ state: "running", ended: undefined }) }), findings: FINDINGS() });
  assert.strictEqual(sectionOf(t), undefined);
  t.box.detail = DETAIL();
  t.fireTimers();
  await tick();
  assert.ok(sectionOf(t), "drawn once the run has ended");
  assert.strictEqual(t.box.gets.filter(([p]) => p.endsWith("/findings")).length, 1);
});

test("findings: an edit stands between the finding's words and its answers, set aside or not; a finding without one is drawn as before", async () => {
  const f = FINDINGS();
  const edit = (target) => ({ target, changes: [{ old: "a", new: "b" }], warn: "Removes a line." });
  f.findings[0].edit = edit("review-notes");
  f.findings[2].edit = edit("set-aside-notes");
  const copied = [];
  const t = await openDetail({ findings: f, copyText: (text, done) => { copied.push(text); done(true); }, setTimeout: () => 0 });
  const parts = (title) => rowOf(t, title).children.map((n) => n.className);
  assert.deepStrictEqual(parts("Two instances are untagged"), ["apprun-finding-head", "apprun-finding-meta t-sm muted", "apprun-edit", "apprun-finding-btns"]);
  assert.deepStrictEqual(parts("A NAT gateway moved 3 GB"), ["apprun-finding-head", "apprun-finding-meta t-sm muted", "apprun-finding-btns"]);
  assert.deepStrictEqual(parts("A tiny thing"), ["apprun-finding-head", "apprun-finding-meta t-sm muted", "apprun-edit", "apprun-finding-btns"]);
  btn(rowOf(t, "A tiny thing"), "Copy").click();
  assert.deepStrictEqual(copied, ["Removes a line.\n\nIn set-aside-notes, replace:\na\n\nwith:\nb"]);
});

test("findings: a repaint keeps the keyboard on the Copy of the same finding", async () => {
  const f = FINDINGS();
  for (const i of [0, 1]) f.findings[i].edit = { target: "review-notes", changes: [{ old: "a", new: "b" }] };
  const t = await openDetail({ findings: f });
  const copy = () => btn(rowOf(t, "A NAT gateway moved 3 GB"), "Copy");
  const before = copy();
  before.focus();
  t.run("apprunPaint()");
  assert.ok(copy() !== before, "the row was drawn again");
  assert.ok(t.box.document.activeElement === copy(), "the new Copy of that row has the focus");
});

// ---- an app that reads GitHub ----------------------------------------------------------------------------------------------------------

test("findings: one that needs the person has a chip that says so, until it is answered", async () => {
  const f = FINDINGS();
  f.findings[0].needs_you = true;
  f.findings[1].needs_you = true; // answered already
  const t = await openDetail({ findings: f });
  assert.deepStrictEqual(texts(rowOf(t, "Two instances are untagged"), "chip"), ["Needs you"]);
  assert.deepStrictEqual(texts(rowOf(t, "A NAT gateway moved 3 GB"), "chip"), []);
  assert.deepStrictEqual(texts(rowOf(t, "A tiny thing"), "chip"), []);
});

test("the run page has the GitHub tokens in a list of their own, and a run without one has no such list", async () => {
  const d = DETAIL();
  d.measured.mints = [{ provider: "github", connection: "", owner: "acme", repos: 3, outcome: "minted", full_access: false, count: 2 },
    { provider: "github", connection: "", owner: "acme-labs", repos: 1, outcome: "not_installed", full_access: false, count: 1 }];
  const t = await openDetail({ detail: d });
  const heads = texts(t.body, "apprun-h3");
  assert.ok(heads.includes("GitHub tokens minted"), heads.join());
  assert.ok(t.body.textContent.includes("2 minted, 1 refused"));
  assert.ok(t.body.textContent.includes("acme: 2 minted, for 3 repositories"));
  assert.ok(t.body.textContent.includes("acme-labs: 1 refused, the GitHub App is not installed there"));
  assert.ok(!texts((await openDetail({})).body, "apprun-h3").includes("GitHub tokens minted"));
});
