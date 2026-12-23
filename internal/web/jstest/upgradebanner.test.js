"use strict";
// upgradebanner.js: the "CuliBox vX is out" banner and Upgrade… (in-UI self-upgrade), against the shared fake DOM. api, askConfirm,
// the timers, Date.now, localStorage, document.hidden, copyText, showToast and mobileActive are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { noticeDom, loadNotices, titleOf, labelsOf, buttonOf, secondOf } = require("./noticepage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");

const OFFER = { current: "v0.61.0", latest: "v0.62.0", notes_url: "https://github.com/culiops/culibox/releases/tag/v0.62.0", newer: true, can_upgrade: true };
const CANNOT = { current: "v0.61.0", latest: "v0.62.0", newer: true, can_upgrade: false, reason: "This CuliBox was not installed from a release.", setup_line: "curl -fsSL https://example.test/setup.sh | sh" };
const CURRENT = { current: "v0.62.0", newer: false, can_upgrade: true };
const RUNNING = { id: 1, state: "running", step: "downloading", target: "v0.62.0", started_ms: 1000, elapsed_ms: 5000 };
const RESTARTING = { id: 1, state: "restarting", target: "v0.62.0", started_ms: 1000, elapsed_ms: 20000, exe: "/home/u/.local/bin/culibox", prev: "/home/u/.local/bin/culibox.prev" };
const FAILED = { id: 1, state: "failed", target: "v0.62.0", started_ms: 1000, elapsed_ms: 9000, error: "GitHub did not answer.", nothing_changed: true, log_path: "/data/upgrade.log" };
const DOCTOR = [{ check: "box image", detail: "older than this CuliBox wants" }, { check: "VM", detail: "must be recreated" }];
const T_OFFER = "CuliBox v0.62.0 is out (you have v0.61.0).";
const T_ROW = "Update to v0.62.0"; // the desktop row says the version; T_OFFER is its tooltip and the phone's title
const CONFIRM = "Upgrade CuliBox to v0.62.0? CuliBox downloads it, checks that GitHub built it from culiops/culibox, replaces itself and restarts. This page reconnects by itself.";
const BOXED_1 = " 1 session runs in a box. It keeps running, but end and reopen it when it suits you: a box made by the older CuliBox does not get the new guard checks until it is recreated.";
const BOXED_N = (n) => " " + n + " sessions run in a box. They keep running, but end and reopen them when it suits you: a box made by the older CuliBox does not get the new guard checks until it is recreated.";
const KEY = "agent-box:upgradeBannerDismissed";
const CLOSED_KEY = "agent-box:upgradeBannerClosedJob";
const DOCTOR_KEY = "agent-box:upgradeDoctorClosed";
const POLLMS = 30 * 60 * 1000;
const JOBMS = 1000;
const METAMS = 2000;
const BACKMS = 90 * 1000;

function err(status, code, msg) { const e = new Error(msg || String(status)); e.status = status; e.code = code || ""; return e; }

function page() {
  const doc = { activeElement: null, hidden: false, ev: {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const slot = doc.createElement("div"); slot.hidden = true;
  const list = noticeDom(doc);
  const timers = new Map();
  const timeouts = new Map();
  let nextTimer = 1;
  const store = new Map();
  const box = {
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, window: { innerWidth: 1280 }, console, Math, JSON, Promise, Array, Object, String, Number,
    Date: { now: () => box.nowMs },
    nowMs: 1000000,
    els: { "upgrade-banner-slot": slot, "side-notices": list },
    phone: false,
    mobileActive: () => box.phone,
    apiOpts: [], fetched: [], posts: [], copied: [], toasts: [], confirms: [],
    upgrade: { report: OFFER, job: null, boxed_sessions: 0, doctor_failures: [] }, // GET /api/upgrade (an Error rejects)
    meta: { version: "v0.61.0" },                // GET /api/meta (an Error rejects)
    postResult: RUNNING,                         // POST /api/upgrade (an Error rejects)
    answer: true,                                // askConfirm's answer
    api: (p, o) => {
      box.fetched.push(p + (o && o.method ? " " + o.method : ""));
      box.apiOpts.push([p, o]);
      let r;
      if (p === "/api/meta") r = box.meta;
      else if (o && o.method === "POST") { box.posts.push(JSON.parse(o.body)); r = box.postResult; }
      else r = box.upgrade;
      return r instanceof Error ? Promise.reject(r) : Promise.resolve(r);
    },
    askConfirm: (o) => { box.confirms.push(o); return Promise.resolve(box.answer); },
    copyText: (t, done) => { box.copied.push(t); done(true); },
    showToast: (m, o) => { box.toasts.push([m, o && o.error]); },
    localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => { store.set(k, String(v)); } },
    setInterval: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearInterval: (id) => { timers.delete(id); },
    setTimeout: (fn, ms) => { const id = nextTimer++; timeouts.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { timeouts.delete(id); },
  };
  doc.getElementById = (id) => box.els[id] || null;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  loadNotices(ctx);
  new vm.Script(read("upgradebanner.js"), { filename: "upgradebanner.js" }).runInContext(ctx);
  const tickMs = (ms) => { for (const t of [...timers.values()]) if (t.ms === ms) t.fn(); };
  const fireTimeout = (ms) => { for (const [id, t] of [...timeouts]) if (t.ms === ms) { timeouts.delete(id); t.fn(); } };
  const count = (ms) => Array.from(timers.values()).filter((t) => t.ms === ms).length;
  return { box, doc, slot, list, timers, timeouts, store, tickMs, fireTimeout, count, run: (code) => vm.runInContext(code, ctx) };
}
const flush = async () => { for (let i = 0; i < 8; i++) await new Promise((r) => setImmediate(r)); };
const labels = labelsOf;
const btn = buttonOf;
const title = titleOf;
const answer = (report, job, extra) => ({ report, job: job || null, boxed_sessions: 0, doctor_failures: [], ...(extra || {}) });
const st = (over) => ({ report: OFFER, job: null, boxed: 0, doctor: [], closedJob: null, doctorClosed: null, restarting: false, notback: false, restartSince: null, target: "", exe: "", prev: "", postError: "", ...over });

// ---- the model ----

test("model: each kind, with its copy", () => {
  const { box } = page();
  const m = (over, dismissed) => box.upgradeBannerModel(st(over), dismissed === undefined ? null : dismissed, 0);
  assert.strictEqual(m({ report: CURRENT }).kind, "none");
  assert.strictEqual(m({ report: null }).kind, "none");
  assert.strictEqual(m({ report: { ...OFFER, newer: false } }).kind, "none");
  const offer = m({});
  assert.strictEqual(offer.kind, "offer");
  assert.strictEqual(offer.title, T_OFFER);
  assert.strictEqual(offer.latest, "v0.62.0");
  const cannot = m({ report: CANNOT });
  assert.strictEqual(cannot.kind, "cannot");
  assert.strictEqual(cannot.title, T_OFFER);
  assert.strictEqual(cannot.reason, CANNOT.reason);
  assert.strictEqual(cannot.setupLine, CANNOT.setup_line);
  const run = m({ job: RUNNING });
  assert.strictEqual(run.kind, "running");
  assert.strictEqual(run.title, "Upgrading to v0.62.0: Downloading (5 s)");
  const fail = m({ job: FAILED });
  assert.strictEqual(fail.kind, "failed");
  assert.strictEqual(fail.title, "The upgrade to v0.62.0 failed: GitHub did not answer. Nothing was changed.");
  assert.strictEqual(fail.logPath, "/data/upgrade.log");
  const rs = m({ job: RESTARTING });
  assert.strictEqual(rs.kind, "restarting");
  assert.strictEqual(rs.title, "Restarting CuliBox v0.62.0…");
  const nb = m({ job: RESTARTING, notback: true });
  assert.strictEqual(nb.kind, "notback");
  assert.strictEqual(nb.title, "CuliBox has not come back. Check the terminal it runs in, or the service log. The previous version is at /home/u/.local/bin/culibox.prev.");
  assert.strictEqual(nb.command, "mv -f /home/u/.local/bin/culibox.prev /home/u/.local/bin/culibox");
  const doc = m({ report: CURRENT, doctor: DOCTOR });
  assert.strictEqual(doc.kind, "doctor");
  assert.strictEqual(doc.title, "After the upgrade, culibox doctor found problems:");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(doc.lines)), DOCTOR);
});

test("model: running step names and the elapsed formatting", () => {
  const { box } = page();
  const t = (step, ms) => box.upgradeBannerModel(st({ job: { ...RUNNING, step, elapsed_ms: ms } }), null, 0).title;
  assert.strictEqual(t("checking", 0), "Upgrading to v0.62.0: Checking (0 s)");
  assert.strictEqual(t("downloading", 59999), "Upgrading to v0.62.0: Downloading (59 s)");
  assert.strictEqual(t("verifying", 60000), "Upgrading to v0.62.0: Verifying (1 min)");
  assert.strictEqual(t("installing", 185000), "Upgrading to v0.62.0: Installing (3 min)");
  assert.strictEqual(t(undefined, 2000), "Upgrading to v0.62.0 (2 s)", "no step yet: no step word");
});

test("model: precedence is restarting > running > failed > doctor > offer > none", () => {
  const { box } = page();
  const k = (over, dismissed) => box.upgradeBannerModel(st(over), dismissed === undefined ? null : dismissed, 0).kind;
  // Everything at once, then peel the winners off one by one.
  const all = { report: OFFER, job: RESTARTING, restarting: true, doctor: DOCTOR };
  assert.strictEqual(k(all), "restarting");
  assert.strictEqual(k({ ...all, notback: true }), "notback");
  assert.strictEqual(k({ ...all, job: RUNNING, restarting: false }), "running");
  assert.strictEqual(k({ ...all, job: FAILED, restarting: false }), "failed");
  assert.strictEqual(k({ ...all, job: FAILED, restarting: false, closedJob: "1:1000" }), "doctor");
  assert.strictEqual(k({ ...all, job: null, restarting: false }), "doctor");
  assert.strictEqual(k({ ...all, job: null, restarting: false, doctorClosed: "v0.61.0" }), "offer");
  assert.strictEqual(k({ ...all, job: null, restarting: false, doctor: [] }), "offer");
  assert.strictEqual(k({ report: CANNOT }), "cannot");
  assert.strictEqual(k({ report: OFFER }, "v0.62.0"), "none");
  assert.strictEqual(k({ report: CANNOT }, "v0.62.0"), "none");
  // A restarting job decides by itself, flag or no flag (a page that loads mid-restart).
  assert.strictEqual(k({ job: RESTARTING }), "restarting");
});

test("model: dismissal is per tag: dismissed v0.62.0 with latest v0.63.0 is an offer", () => {
  const { box } = page();
  const r = { ...OFFER, latest: "v0.63.0" };
  assert.strictEqual(box.upgradeBannerModel(st({ report: r }), "v0.62.0", 0).kind, "offer");
  assert.strictEqual(box.upgradeBannerModel(st({ report: r }), "v0.63.0", 0).kind, "none");
  assert.strictEqual(box.upgradeBannerModel(st({ report: OFFER }), "v0.62.0", 0).kind, "none");
});

test("model: closing a failed job hides that job only; ids restart, so the start time is part of the key", () => {
  const { box } = page();
  const k = (job, closed) => box.upgradeBannerModel(st({ job, closedJob: closed }), null, 0).kind;
  assert.strictEqual(k(FAILED, "1:1000"), "offer");
  assert.strictEqual(k(FAILED, "1:999"), "failed", "same id, another start: a different job");
  assert.strictEqual(k({ ...FAILED, id: 2 }, "1:1000"), "failed");
});

test("model: the doctor banner's Close is remembered per version", () => {
  const { box } = page();
  const k = (report, closed) => box.upgradeBannerModel(st({ report, doctor: DOCTOR, doctorClosed: closed }), null, 0).kind;
  assert.strictEqual(k(CURRENT, "v0.62.0"), "none");
  assert.strictEqual(k({ ...CURRENT, current: "v0.63.0" }, "v0.62.0"), "doctor", "a later upgrade brings it back");
});

test("model: not back names the rollback line only when exe and prev are both known; the previous version sentence needs prev", () => {
  const { box } = page();
  const nb = (job, over) => box.upgradeBannerModel(st({ job, restarting: true, notback: true, ...over }), null, 0);
  assert.strictEqual(nb({ ...RESTARTING, exe: "" }).command, "");
  assert.strictEqual(nb({ ...RESTARTING, prev: "" }).command, "");
  assert.strictEqual(nb({ ...RESTARTING, prev: "" }).title, "CuliBox has not come back. Check the terminal it runs in, or the service log.");
  // The server is gone during a restart: exe and prev come from the last job seen.
  const kept = nb({ id: 1, state: "restarting", target: "v0.62.0", started_ms: 1000 }, { exe: "/a/culibox", prev: "/a/culibox.prev", target: "v0.62.0" });
  assert.strictEqual(kept.command, "mv -f /a/culibox.prev /a/culibox");
  assert.strictEqual(nb({ ...RESTARTING, exe: "/a b/culibox", prev: "/a b/it's.prev" }).command, "mv -f '/a b/it'\\''s.prev' '/a b/culibox'", "a path with a space or a quote is one shell word");
});

test("model: restarting for 90 s is not back even when no timer fired (a sleeping tab)", () => {
  const { box } = page();
  const s = st({ job: RESTARTING, restarting: true, restartSince: 5000 });
  assert.strictEqual(box.upgradeBannerModel(s, null, 5000 + BACKMS - 1).kind, "restarting");
  assert.strictEqual(box.upgradeBannerModel(s, null, 5000 + BACKMS).kind, "notback");
});

test("confirm text, exactly: 0, 1 and 3 boxed sessions", () => {
  const { box } = page();
  assert.strictEqual(box.upgradeBannerConfirm(OFFER, 0), CONFIRM);
  assert.strictEqual(box.upgradeBannerConfirm(OFFER, undefined), CONFIRM);
  assert.strictEqual(box.upgradeBannerConfirm(OFFER, 1), CONFIRM + BOXED_1);
  assert.strictEqual(box.upgradeBannerConfirm(OFFER, 3), CONFIRM + BOXED_N(3));
});

// ---- the offer ----

test("offer on the desktop: a row with Upgrade…, and What's new and Dismiss in its menu", async () => {
  const { box, doc, list: slot } = page();
  box.upgradeBannerStart();
  await flush();
  assert.deepStrictEqual(box.fetched.slice(0, 1), ["/api/upgrade"]);
  assert.strictEqual(slot.hidden, false);
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-plain");
  assert.strictEqual(b.getAttribute("role"), "status");
  assert.strictEqual(title(slot), T_ROW);
  assert.strictEqual(slot.querySelector(".sr-only").textContent, T_OFFER, "which version is installed is the tooltip");
  assert.strictEqual(slot.querySelector(".nact").textContent, "Upgrade…");
  assert.deepStrictEqual(labels(slot), ["Upgrade…", "What's new", "Dismiss"]);
  slot.querySelector(".nmore").click();
  const a = doc.body.querySelector(".notice-menu").querySelector("a");
  assert.strictEqual(a.textContent, "What's new");
  assert.strictEqual(a.getAttribute("href"), OFFER.notes_url);
  assert.strictEqual(a.getAttribute("target"), "_blank");
  assert.strictEqual(a.getAttribute("rel"), "noopener noreferrer");
});

test("offer: no What's new without notes_url, and never a link that is not https", async () => {
  const p = page();
  p.box.upgrade = answer({ ...OFFER, notes_url: "" });
  p.box.upgradeBannerStart();
  await flush();
  assert.deepStrictEqual(labels(p.list), ["Upgrade…", "Dismiss"]);
  const q = page();
  q.box.upgrade = answer({ ...OFFER, notes_url: "javascript:alert(1)" });
  q.box.upgradeBannerStart();
  await flush();
  assert.deepStrictEqual(labels(q.list), ["Upgrade…", "Dismiss"]);
});

test("Dismiss stores the tag, hides the banner, survives a reload and ends when the tag changes", async () => {
  const { box, list: slot, store, tickMs } = page();
  box.upgradeBannerStart();
  await flush();
  btn(slot, "Dismiss").click();
  assert.strictEqual(store.get(KEY), "v0.62.0");
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(slot.hidden, true, "the same tag stays dismissed");
  box.upgrade = answer({ ...OFFER, latest: "v0.63.0" });
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(slot.hidden, false, "a newer tag brings it back");
  const p2 = page();
  p2.store.set(KEY, "v0.62.0");
  p2.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(p2.list.hidden, true);
});

test("a localStorage that throws does not break the banner, Dismiss or Close", async () => {
  const { box, list: slot } = page();
  box.localStorage = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); } };
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(slot.hidden, false);
  btn(slot, "Dismiss").click();
  assert.strictEqual(slot.hidden, true, "dismissed for this page load at least");
  const p = page();
  p.box.localStorage = box.localStorage;
  p.box.upgrade = answer(OFFER, FAILED);
  p.box.upgradeBannerStart();
  await flush();
  btn(p.list, "Close").click();
  assert.strictEqual(title(p.list), T_ROW, "closed for this page load at least");
});

test("cannot: the reason, the setup line in mono with Copy, and Dismiss; no Upgrade…", async () => {
  const { box, list: slot, store } = page();
  box.upgrade = answer(CANNOT);
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(slot), T_ROW);
  assert.deepStrictEqual(labels(slot), ["Copy", "Dismiss"]);
  const ps = Array.from(slot.querySelectorAll("p"));
  assert.strictEqual(ps[0].textContent, CANNOT.reason);
  assert.strictEqual(slot.querySelector("code").textContent, CANNOT.setup_line);
  assert.strictEqual(slot.querySelectorAll("a").length, 0);
  btn(slot, "Copy").click();
  assert.deepStrictEqual(box.copied, [CANNOT.setup_line]);
  assert.strictEqual(box.toasts[0][1], false);
  box.copyText = (t, done) => done(false);
  btn(slot, "Copy").click();
  assert.strictEqual(box.toasts[1][1], true);
  btn(slot, "Dismiss").click();
  assert.strictEqual(store.get(KEY), "v0.62.0");
  assert.strictEqual(slot.hidden, true);
});

test("server strings reach the page as text: reason, setup_line, error, log path, doctor lines", async () => {
  const evil = "<img src=x onerror=1>";
  const p = page();
  p.box.upgrade = answer({ ...CANNOT, reason: evil, setup_line: evil });
  p.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(p.list.querySelectorAll("p")[0].textContent, evil);
  assert.strictEqual(p.list.querySelector("code").textContent, evil);
  assert.strictEqual(p.list.querySelector("img"), null);
  const q = page();
  q.box.upgrade = answer(OFFER, { ...FAILED, error: evil, log_path: evil, target: evil });
  q.box.upgradeBannerStart();
  await flush();
  assert.ok(title(q.list).includes(evil));
  assert.strictEqual(secondOf(q.list), "Log: " + evil);
  assert.strictEqual(q.list.querySelector("img"), null);
  const d = page();
  d.box.upgrade = answer(CURRENT, null, { doctor_failures: [{ check: evil, detail: evil }] });
  d.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(d.list.querySelectorAll("p")[0].textContent, evil + ": " + evil);
  assert.strictEqual(d.list.querySelector("img"), null);
});

// ---- Upgrade… and the job ----

test("Upgrade…: the confirm has the exact copy and a Cancel changes nothing", async () => {
  const { box, list: slot } = page();
  box.answer = false;
  box.upgrade = answer(OFFER, null, { boxed_sessions: 3 });
  box.upgradeBannerStart();
  await flush();
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
  const c = box.confirms[0];
  assert.strictEqual(c.title, "Upgrade CuliBox to v0.62.0?");
  assert.strictEqual(c.title + " " + c.body, CONFIRM + BOXED_N(3));
  assert.strictEqual(c.confirmLabel, "Upgrade");
  assert.strictEqual(c.focusCancel, true);
  assert.ok(!c.danger);
  assert.deepStrictEqual(box.posts, []);
});

test("a second click while the confirm is open asks once", async () => {
  const { box, list: slot } = page();
  let resolve;
  box.askConfirm = (o) => { box.confirms.push(o); return new Promise((r) => { resolve = r; }); };
  box.upgradeBannerStart();
  await flush();
  const b = btn(slot, "Upgrade…");
  b.click();
  b.click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
  resolve(false);
  await flush();
});

test("confirmed: POST the tag the user saw; the running banner follows the job every second", async () => {
  const { box, list: slot, timers, tickMs, count } = page();
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(timers.size, 1, "only the report poll before a job");
  btn(slot, "Upgrade…").click();
  await flush();
  assert.deepStrictEqual(box.posts, [{ tag: "v0.62.0" }]);
  assert.strictEqual(count(JOBMS), 1);
  const b = slot.children[0];
  assert.strictEqual(b.getAttribute("role"), "status");
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
  assert.deepStrictEqual(labels(slot), [], "no button while it runs");
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying", elapsed_ms: 61000 });
  const before = box.fetched.length;
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(box.fetched.length, before + 1);
  assert.strictEqual(slot.children[0], b, "a running banner is updated in place, not rebuilt each second");
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Verifying (1 min)");
  box.upgrade = answer(OFFER, FAILED);
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(count(JOBMS), 0, "the job poll stopped");
  assert.strictEqual(title(slot), "The upgrade to v0.62.0 failed: GitHub did not answer. Nothing was changed.");
});

// duringConfirm(box, fn): the user reads the dialog; fn runs meanwhile (another tab acts), then they confirm.
const duringConfirm = (box, fn) => { box.askConfirm = (o) => { box.confirms.push(o); fn(); return Promise.resolve(true); }; };

test("409 upgrade_running: the page follows the running job (GET, then the running view), no error", async () => {
  const { box, list: slot, count } = page();
  box.postResult = err(409, "upgrade_running", "CuliBox is already being upgraded");
  box.upgradeBannerStart();
  await flush();
  duringConfirm(box, () => { box.upgrade = answer(OFFER, { ...RUNNING, id: 4, started_ms: 3000 }); }); // another tab clicked first
  btn(slot, "Upgrade…").click();
  await flush();
  assert.deepStrictEqual(box.posts, [{ tag: "v0.62.0" }], "this page did POST, and was refused");
  assert.strictEqual(box.toasts.length, 0);
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
  assert.strictEqual(count(JOBMS), 1);
  assert.strictEqual(slot.querySelectorAll(".img-err").length, 0);
});

test("another refusal: the server's words as one line in the banner, Dismiss kept, no job", async () => {
  for (const e of [err(403, "", "upgrading CuliBox needs this page's signed-in browser session"), err(409, "binary_replaced", "CuliBox was replaced on disk since it started. Restart it first."), err(400, "bad_tag", "The version to install must be a release tag such as v1.2.3."), err(500, "", "Could not start the upgrade.")]) {
    const { box, list: slot, count } = page();
    box.postResult = e;
    box.upgradeBannerStart();
    await flush();
    btn(slot, "Upgrade…").click();
    await flush();
    assert.strictEqual(slot.querySelectorAll(".img-err").length, 1, e.message);
    assert.strictEqual(slot.querySelector(".img-err").textContent, e.message);
    assert.ok(labels(slot).includes("Dismiss"));
    assert.strictEqual(count(JOBMS), 0);
    assert.strictEqual(box.toasts.length, 0);
    assert.strictEqual(title(slot), T_ROW);
  }
});

test("a 409 that says the page is out of date asks the server again", async () => {
  const { box, list: slot } = page();
  box.postResult = err(409, "not_upgradable", "this CuliBox cannot upgrade itself");
  box.upgradeBannerStart();
  await flush();
  duringConfirm(box, () => { box.upgrade = answer(CANNOT); });
  const n = box.fetched.filter((p) => p === "/api/upgrade").length;
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/upgrade").length, n + 2, "once before the confirm, once after the refusal");
  assert.deepStrictEqual(labels(slot), ["Copy", "Dismiss"], "now the cannot banner");
  assert.strictEqual(slot.querySelector(".img-err").textContent, "this CuliBox cannot upgrade itself");
});

test("the confirm asks the server first: the boxed count is today's (load said 0, now 2)", async () => {
  const { box, list: slot } = page();
  box.answer = false;
  box.upgradeBannerStart();
  await flush();
  box.upgrade = answer(OFFER, null, { boxed_sessions: 2 }); // sessions were started in boxes after this page loaded
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
  assert.strictEqual(box.confirms[0].title + " " + box.confirms[0].body, CONFIRM + BOXED_N(2));
});

test("the confirm: a fresh GET that shows another tab's running job aborts it and follows the job", async () => {
  const { box, list: slot, count } = page();
  box.upgradeBannerStart();
  await flush();
  box.upgrade = answer(OFFER, { ...RUNNING, id: 2, started_ms: 4000 });
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 0, "no dialog");
  assert.deepStrictEqual(box.posts, []);
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
  assert.strictEqual(count(JOBMS), 1);
});

test("the confirm: a fresh GET that shows the release is gone (or cannot be installed) shows that banner, no dialog", async () => {
  const { box, list: slot } = page();
  box.upgradeBannerStart();
  await flush();
  box.upgrade = answer(CANNOT);
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 0);
  assert.deepStrictEqual(labels(slot), ["Copy", "Dismiss"]);
});

test("a job running at page load is picked up and polled", async () => {
  const { box, list: slot, count } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, id: 5 });
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
  assert.strictEqual(count(JOBMS), 1);
});

test("job poll: no new request while one is pending; a reply for an older job is ignored", async () => {
  const { box, list: slot, tickMs } = page();
  box.upgrade = answer(OFFER, RUNNING);
  box.upgradeBannerStart();
  await flush();
  let resolve;
  box.upgrade = new Promise((r) => { resolve = r; });
  const before = box.fetched.length;
  tickMs(JOBMS); tickMs(JOBMS); tickMs(JOBMS);
  assert.strictEqual(box.fetched.length, before + 1, "three ticks while one request is pending ask once");
  resolve(answer(OFFER, { ...RUNNING, started_ms: 10, elapsed_ms: 99000 })); // an older job's answer
  await flush();
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
  const opts = box.apiOpts.slice(-1)[0];
  assert.strictEqual(opts[1].timeoutMs, 10000, "the poll has a deadline");
});

test("job poll: a late running reply after the job was seen failed does not bring the running banner back", async () => {
  const { box, list: slot, tickMs, count, run } = page();
  box.upgrade = answer(OFFER, RUNNING);
  box.upgradeBannerStart();
  await flush();
  box.upgrade = answer(OFFER, FAILED);
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(count(JOBMS), 0);
  box.upgrade = answer(OFFER, { ...RUNNING });
  run("upgradeBannerFetch()");
  await flush();
  assert.ok(title(slot).startsWith("The upgrade to v0.62.0 failed"));
  assert.strictEqual(count(JOBMS), 0);
});

// ---- failed ----

test("failed: the error, Nothing was changed, the log line, and Close; Close is remembered by id and start", async () => {
  const { box, list: slot, store } = page();
  box.upgrade = answer(OFFER, FAILED);
  box.upgradeBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-red is-wrap");
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(title(slot), "The upgrade to v0.62.0 failed: GitHub did not answer. Nothing was changed.");
  assert.strictEqual(secondOf(slot), "Log: /data/upgrade.log");
  assert.deepStrictEqual(labels(slot), ["Close"]);
  btn(slot, "Close").click();
  assert.strictEqual(store.get(CLOSED_KEY), "1:1000");
  assert.strictEqual(title(slot), T_ROW, "the offer comes back so the user can try again");
  // A reload: the same failed job stays closed; another one does not.
  const p2 = page();
  p2.store.set(CLOSED_KEY, "1:1000");
  p2.box.upgrade = answer(OFFER, FAILED);
  p2.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(p2.list), T_ROW);
  const p3 = page();
  p3.store.set(CLOSED_KEY, "1:1000");
  p3.box.upgrade = answer(OFFER, { ...FAILED, started_ms: 9999 });
  p3.box.upgradeBannerStart();
  await flush();
  assert.ok(title(p3.list).startsWith("The upgrade to"));
});

test("failed: no Nothing was changed when it did change something; no Log line without a log_path", async () => {
  const { box, list: slot } = page();
  box.upgrade = answer(OFFER, { ...FAILED, nothing_changed: false, log_path: "", error: "Installed v0.62.0, but CuliBox could not restart itself." });
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(slot), "The upgrade to v0.62.0 failed: Installed v0.62.0, but CuliBox could not restart itself.");
  assert.strictEqual(secondOf(slot), "", "no Log line");
});

// ---- the restart ----

test("restarting: entered from the POST's job; polls /api/meta every 2 s; the target's version clears the banner", async () => {
  const { box, list: slot, tickMs, count, timeouts } = page();
  box.postResult = RESTARTING;
  box.upgradeBannerStart();
  await flush();
  btn(slot, "Upgrade…").click();
  await flush();
  box.upgrade = answer(OFFER, RESTARTING); // the old server, still draining, says so
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  assert.strictEqual(count(JOBMS), 0, "the job poll stopped");
  assert.strictEqual(count(METAMS), 1);
  assert.strictEqual(timeouts.size, 1);
  assert.deepStrictEqual(labels(slot), []);
  const n = box.fetched.filter((p) => p === "/api/meta").length;
  tickMs(METAMS);
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/meta").length, n + 1);
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "the old version still answers: keep waiting");
  box.meta = err(0, "", "failed to fetch");
  tickMs(METAMS);
  await flush();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "no answer: keep waiting");
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS);
  await flush();
  assert.strictEqual(slot.hidden, true, "cleared; the updated banner takes over");
  assert.strictEqual(slot.children.length, 0);
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(timeouts.size, 0, "the 90 s timer was cancelled");
});

test("not back, then CuliBox answers with another version and no job (a rollback): the wait ends", async () => {
  const { box, list: slot, tickMs, fireTimeout, count, timeouts } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  fireTimeout(BACKMS);
  assert.ok(title(slot).startsWith("CuliBox has not come back"));
  box.meta = { version: "v0.61.0" };
  box.upgrade = answer(OFFER); // a new process: no job
  tickMs(METAMS);
  await flush();
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(timeouts.size, 0);
  assert.strictEqual(title(slot), T_ROW, "the offer is back");
});

test("restarting: entered from a GET (a page opened mid-restart)", async () => {
  const { box, list: slot, count } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  assert.strictEqual(count(METAMS), 1);
});

test("restarting: the meta poll is skipped while the tab is hidden", async () => {
  const { box, doc, tickMs } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  doc.hidden = true;
  const n = box.fetched.length;
  tickMs(METAMS);
  await flush();
  assert.strictEqual(box.fetched.length, n);
});

test("not back: the 90 s timer fires with fake timers, even while /api/meta keeps failing; exe and prev survive from the last job", async () => {
  const { box, list: slot, tickMs, fireTimeout, timeouts } = page();
  box.upgrade = answer(OFFER, RUNNING);
  box.upgradeBannerStart();
  await flush();
  box.upgrade = answer(OFFER, RESTARTING);
  tickMs(JOBMS);
  await flush();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  assert.deepStrictEqual(Array.from(timeouts.values()).map((t) => t.ms), [BACKMS]);
  box.meta = err(0, "", "failed to fetch");
  box.upgrade = err(0, "", "failed to fetch"); // the server is gone
  tickMs(METAMS);
  await flush();
  fireTimeout(BACKMS);
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-red is-wrap");
  assert.strictEqual(b.getAttribute("role"), "alert");
  assert.strictEqual(title(slot), "CuliBox has not come back. Check the terminal it runs in, or the service log. The previous version is at /home/u/.local/bin/culibox.prev.");
  assert.strictEqual(slot.querySelector("code").textContent, "mv -f /home/u/.local/bin/culibox.prev /home/u/.local/bin/culibox");
  assert.deepStrictEqual(labels(slot), ["Copy"]);
  btn(slot, "Copy").click();
  assert.deepStrictEqual(box.copied, ["mv -f /home/u/.local/bin/culibox.prev /home/u/.local/bin/culibox"]);
  // It comes back later after all: the banner clears.
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS);
  await flush();
  assert.strictEqual(slot.hidden, true);
});

test("not back without exe or prev: the sentence and no code line", async () => {
  const { box, list: slot, fireTimeout } = page();
  box.upgrade = answer(OFFER, { id: 1, state: "restarting", target: "v0.62.0", started_ms: 1000, elapsed_ms: 1 });
  box.upgradeBannerStart();
  await flush();
  fireTimeout(BACKMS);
  assert.strictEqual(title(slot), "CuliBox has not come back. Check the terminal it runs in, or the service log.");
  assert.strictEqual(slot.querySelector("code"), null);
  assert.deepStrictEqual(labels(slot), []);
});

test("restarting: a restart that fails (the job ends failed) shows the failure and stops the wait", async () => {
  const { box, list: slot, tickMs, count, timeouts } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.61.0" }; // the old server still answers
  box.upgrade = answer(OFFER, { ...RESTARTING, state: "failed", error: "Installed v0.62.0, but CuliBox could not restart itself. Restart CuliBox to finish.", exe: "/x", prev: "/y" });
  tickMs(METAMS);
  await flush();
  assert.ok(title(slot).startsWith("The upgrade to v0.62.0 failed: Installed v0.62.0"));
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(timeouts.size, 0);
});

const INSTALLING = { ...RUNNING, step: "installing" };
const down = () => err(0, "", "failed to fetch"); // no HTTP answer at all (the real api() rejects with no status)

const WAITING = (n) => "Upgrading to v0.62.0: waiting for CuliBox to answer (" + n + ")";
const NOTBACK_LOST = "CuliBox has not come back. Check the terminal it runs in, or the service log.";

test("lost contact (three in a row) during a running job, whatever the step: the neutral waiting view, no install claim", async () => {
  for (const step of ["checking", "downloading", "verifying", "installing"]) {
    const { box, list: slot, tickMs, count, timeouts } = page();
    box.upgrade = answer(OFFER, { ...RUNNING, step, elapsed_ms: 5000 });
    box.upgradeBannerStart();
    await flush();
    box.upgrade = down();
    tickMs(JOBMS); await flush();
    tickMs(JOBMS); await flush();
    assert.ok(title(slot).startsWith("Upgrading to v0.62.0: "), step + ": two drops, still the running view");
    assert.strictEqual(count(METAMS), 0, step);
    tickMs(JOBMS); await flush();
    assert.strictEqual(title(slot), WAITING("5 s"), step);
    assert.ok(!title(slot).includes("Restarting") && !title(slot).includes("Installing"), step + ": no install claim");
    assert.strictEqual(slot.querySelectorAll("code").length, 0, step + ": no rollback line");
    assert.strictEqual(count(METAMS), 1, step + ": /api/meta every 2 s");
    assert.strictEqual(count(JOBMS), 1, step + ": the job poll goes on");
    assert.deepStrictEqual(Array.from(timeouts.values()).map((t) => t.ms), [BACKMS], step);
    // The elapsed time keeps ticking from the job's start (the last answer's elapsed plus the time since it arrived).
    box.nowMs += 20000;
    tickMs(JOBMS); await flush();
    assert.strictEqual(title(slot), WAITING("25 s"), step);
    assert.deepStrictEqual(labels(slot), [], step);
  }
});

test("waiting: the neutral view ticks in place, and a running answer from CuliBox ends the wait", async () => {
  const { box, list: slot, tickMs, count, timeouts } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  const b = slot.children[0];
  assert.strictEqual(b.getAttribute("aria-live"), "off");
  box.nowMs += 3000;
  tickMs(JOBMS); await flush();
  assert.strictEqual(slot.children[0], b, "updated in place, not rebuilt");
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying", elapsed_ms: 12000 });
  tickMs(JOBMS); await flush();
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Verifying (12 s)", "recovered");
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(timeouts.size, 0);
});

test("waiting for 90 s: not back, WITHOUT the previous version and WITHOUT the mv line (no restarting job was seen)", async () => {
  const { box, list: slot, tickMs, fireTimeout } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  box.meta = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  tickMs(METAMS); await flush();
  fireTimeout(BACKMS);
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-red is-wrap");
  assert.strictEqual(title(slot), NOTBACK_LOST);
  assert.strictEqual(slot.querySelector("code"), null);
  assert.deepStrictEqual(labels(slot), []);
});

test("model: not back after lost contact never shows prev or the command, even if the state holds them; a restarting job does", () => {
  const { box } = page();
  const m = (over) => box.upgradeBannerModel(st({ job: RUNNING, restarting: true, notback: true, exe: "/a/culibox", prev: "/a/culibox.prev", target: "v0.62.0", ...over }), null, 0);
  const lost = m({ lost: true });
  assert.strictEqual(lost.kind, "notback");
  assert.strictEqual(lost.mayRollback, false);
  assert.strictEqual(lost.command, "");
  assert.strictEqual(lost.title, NOTBACK_LOST);
  assert.strictEqual(m({ lost: true, notback: false }).kind, "waiting");
  const seen = m({ lost: true, job: { ...RESTARTING, exe: "/a/culibox", prev: "/a/culibox.prev" } });
  assert.strictEqual(seen.mayRollback, true, "a job seen in restarting wins over lost");
  assert.strictEqual(seen.command, "mv -f /a/culibox.prev /a/culibox");
  assert.strictEqual(m({ lost: false, job: RESTARTING, exe: "", prev: "" }).kind, "notback");
});

test("lost contact is no answer or a proxy's 502/503/504; any other status (401, 403, 404, 500) is CuliBox itself answering", async () => {
  for (const status of [0, undefined, 502, 503, 504]) {
    const { box, list: slot, tickMs } = page();
    box.upgrade = answer(OFFER, RUNNING);
    box.upgradeBannerStart();
    await flush();
    box.upgrade = status === undefined ? Object.assign(new Error("failed to fetch"), {}) : err(status, "", "x");
    for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
    assert.strictEqual(title(slot), WAITING("5 s"), "status " + status);
  }
  const timedOut = Object.assign(new Error("timed out"), { timedOut: true });
  const p = page();
  p.box.upgrade = answer(OFFER, RUNNING);
  p.box.upgradeBannerStart();
  await flush();
  p.box.upgrade = timedOut;
  for (let i = 0; i < 3; i++) { p.tickMs(JOBMS); await flush(); }
  assert.strictEqual(title(p.list), WAITING("5 s"), "a timeout");
  for (const status of [401, 403, 404, 500]) {
    const { box, list: slot, tickMs, count } = page();
    box.upgrade = answer(OFFER, RUNNING);
    box.upgradeBannerStart();
    await flush();
    box.upgrade = err(status, "", "x");
    for (let i = 0; i < 8; i++) { tickMs(JOBMS); await flush(); }
    assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)", "status " + status);
    assert.strictEqual(count(METAMS), 0, "status " + status);
  }
  // An HTTP answer between two drops starts the count over.
  const { box, list: slot, tickMs, count } = page();
  box.upgrade = answer(OFFER, RUNNING);
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down(); tickMs(JOBMS); await flush(); tickMs(JOBMS); await flush();
  box.upgrade = err(404, "", "not found"); tickMs(JOBMS); await flush(); // not 401/403: those stop the poll (signed out)
  assert.strictEqual(count(JOBMS), 1, "the poll goes on");
  box.upgrade = down(); tickMs(JOBMS); await flush(); tickMs(JOBMS); await flush();
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Downloading (5 s)");
});

test("waiting, then a job-less answer whose current is the target: back, and the doctor watch starts", async () => {
  const { box, list: slot, tickMs, count, timeouts } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  assert.strictEqual(title(slot), WAITING("5 s"));
  box.upgrade = answer(CURRENT); // CuliBox v0.62.0 answers with no job
  tickMs(JOBMS); await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(count(JOBMS), 0);
  assert.strictEqual(timeouts.size, 0);
  assert.strictEqual(count(10000), 1, "the doctor watch started");
  box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  tickMs(10000); await flush();
  assert.strictEqual(title(slot), "After the upgrade, culibox doctor found problems:");
});

test("waiting, then a job-less answer from the OLD version (a crash before the install, a rollback): the wait ends, the report shows, no doctor watch", async () => {
  for (const notback of [false, true]) {
    const { box, list: slot, tickMs, count, timeouts, fireTimeout } = page();
    box.upgrade = answer(OFFER, { ...RUNNING, step: "downloading" });
    box.upgradeBannerStart();
    await flush();
    box.upgrade = down();
    box.meta = down();
    for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
    if (notback) fireTimeout(BACKMS);
    box.upgrade = answer(OFFER);
    tickMs(JOBMS); await flush();
    assert.strictEqual(title(slot), T_ROW, "notback=" + notback);
    assert.strictEqual(count(METAMS), 0);
    assert.strictEqual(count(JOBMS), 0);
    assert.strictEqual(count(10000), 0, "no doctor watch");
    assert.strictEqual(timeouts.size, 0);
  }
});

test("waiting, then CuliBox answers with a failed job: that view", async () => {
  const { box, list: slot, tickMs, count } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  box.upgrade = answer(OFFER, FAILED);
  tickMs(JOBMS); await flush();
  assert.ok(title(slot).startsWith("The upgrade to v0.62.0 failed"));
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(count(JOBMS), 0);
});

test("waiting, then /api/meta answers with the target version: back (the doctor watch starts)", async () => {
  const { box, list: slot, tickMs, count } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "verifying" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS); await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(count(10000), 1);
});

test("a server that crashed before the install and came back with no job clears the running view", async () => {
  const { box, list: slot, tickMs, count } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "downloading" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 4; i++) { tickMs(JOBMS); await flush(); }
  box.upgrade = answer(OFFER); // a new process: the job is gone, nothing was installed
  tickMs(JOBMS); await flush();
  assert.strictEqual(title(slot), T_ROW);
  assert.strictEqual(count(JOBMS), 0);
});

test("401 answers never mean the server is gone: any HTTP answer proves it is up, even in the installing step", async () => {
  const { box, list: slot, tickMs, count, timeouts } = page();
  box.upgrade = answer(OFFER, INSTALLING);
  box.upgradeBannerStart();
  await flush();
  box.upgrade = err(401, "", "sign in again");
  for (let i = 0; i < 8; i++) { tickMs(JOBMS); await flush(); }
  assert.strictEqual(title(slot), "Upgrading to v0.62.0: Installing (5 s)");
  assert.strictEqual(count(METAMS), 0);
  assert.strictEqual(timeouts.size, 0);
  // Two drops, an HTTP answer in between: the count starts over.
  box.upgrade = down(); tickMs(JOBMS); await flush(); tickMs(JOBMS); await flush();
  box.upgrade = err(500, "", "boom"); tickMs(JOBMS); await flush();
  box.upgrade = down(); tickMs(JOBMS); await flush(); tickMs(JOBMS); await flush();
  assert.strictEqual(count(METAMS), 0, "two and two with an HTTP answer between is not three in a row");
});

test("waiting, then a poll sees the job in restarting: the restarting view, and not back then shows prev and the mv line", async () => {
  const { box, list: slot, tickMs, count, fireTimeout } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "installing" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  assert.strictEqual(title(slot), WAITING("5 s"));
  box.upgrade = answer(OFFER, RESTARTING); // the server grace: it still answers for a moment
  tickMs(JOBMS); await flush();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  assert.strictEqual(count(JOBMS), 0);
  assert.strictEqual(count(METAMS), 1, "still one wait, not two");
  box.upgrade = down();
  box.meta = down();
  fireTimeout(BACKMS);
  assert.strictEqual(title(slot), "CuliBox has not come back. Check the terminal it runs in, or the service log. The previous version is at /home/u/.local/bin/culibox.prev.");
  assert.strictEqual(slot.querySelector("code").textContent, "mv -f /home/u/.local/bin/culibox.prev /home/u/.local/bin/culibox");
});

test("a new job starts from nothing: an earlier upgrade's exe, prev and target never reach a later not-back line", async () => {
  const { box, list: slot, tickMs, fireTimeout, run } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(run("upgradeBannerS.prev"), RESTARTING.prev);
  // That restart failed to start: the job ends failed (same job, so exe and prev stay).
  box.meta = { version: "v0.61.0" };
  box.upgrade = answer(OFFER, { ...RESTARTING, state: "failed", error: "could not restart" });
  tickMs(METAMS); await flush();
  assert.strictEqual(run("upgradeBannerS.prev"), RESTARTING.prev);
  // A new job (another start time, another target) reaches its install step, then the server drops.
  box.upgrade = answer(OFFER, { id: 2, state: "running", step: "installing", target: "v0.63.0", started_ms: 9000, elapsed_ms: 100 });
  run("upgradeBannerFetch()");
  await flush();
  assert.strictEqual(run("upgradeBannerS.prev"), "");
  assert.strictEqual(run("upgradeBannerS.exe"), "");
  assert.strictEqual(run("upgradeBannerS.target"), "v0.63.0");
  box.upgrade = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  fireTimeout(BACKMS);
  assert.ok(title(slot).startsWith("CuliBox has not come back"));
  assert.ok(!title(slot).includes("culibox.prev"), "no stale previous-binary path");
  assert.strictEqual(slot.querySelector("code"), null, "no stale mv line");
});

test("coming back clears target, exe and prev", async () => {
  const { box, tickMs, run } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS); await flush();
  assert.strictEqual(run("upgradeBannerS.target + upgradeBannerS.exe + upgradeBannerS.prev"), "");
});

// ---- the tab becoming visible ----

const becomeVisible = (doc) => { doc.hidden = false; for (const f of doc.ev.visibilitychange || []) f(); };

test("visible again: one report fetch, so a hidden tab does not contradict the updated banner for 30 min", async () => {
  const { box, doc, list: slot } = page();
  box.upgradeBannerStart();
  await flush();
  const n = box.fetched.length;
  doc.hidden = true;
  doc.ev.visibilitychange.forEach((f) => f());
  assert.strictEqual(box.fetched.length, n, "hidden: no fetch");
  box.upgrade = answer(CURRENT);
  becomeVisible(doc);
  await flush();
  assert.strictEqual(box.fetched.length, n + 1);
  assert.strictEqual(slot.hidden, true);
});

test("visible again during the restart wait: one meta try before any not-back shows; it clears when the new version answers", async () => {
  const { box, doc, list: slot, fireTimeout } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  doc.hidden = true;
  fireTimeout(BACKMS); // the throttled timer ran out while hidden
  let resolve;
  box.meta = new Promise((r) => { resolve = r; });
  becomeVisible(doc);
  await flush();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "no not-back flash before the meta try answers");
  box.upgrade = answer(CURRENT);
  resolve({ version: "v0.62.0" });
  await flush();
  assert.strictEqual(slot.hidden, true);
});

test("visible again during the restart wait: when the meta try fails too, not back shows", async () => {
  const { box, doc, list: slot, fireTimeout } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  doc.hidden = true;
  fireTimeout(BACKMS);
  box.meta = down();
  box.upgrade = down();
  becomeVisible(doc);
  await flush();
  assert.ok(title(slot).startsWith("CuliBox has not come back"));
});

// ---- the refused Upgrade's line, the doctor watch, Close ----

test("a refused Upgrade's error line ends with the next successful periodic fetch", async () => {
  const { box, list: slot, tickMs } = page();
  box.postResult = err(403, "", "upgrading CuliBox needs this page's signed-in browser session");
  box.upgradeBannerStart();
  await flush();
  btn(slot, "Upgrade…").click();
  await flush();
  assert.strictEqual(slot.querySelectorAll(".img-err").length, 1);
  box.upgrade = err(500, "", "boom");
  tickMs(POLLMS); await flush();
  assert.strictEqual(slot.querySelectorAll(".img-err").length, 1, "a failed fetch keeps it");
  box.upgrade = answer(OFFER);
  tickMs(POLLMS); await flush();
  assert.strictEqual(slot.querySelectorAll(".img-err").length, 0);
  assert.strictEqual(title(slot), T_ROW);
});

test("the doctor watch counts only the tries it made: hidden ticks cost nothing", async () => {
  const { box, doc, tickMs, count } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS); await flush();
  const n = box.fetched.length;
  doc.hidden = true;
  for (let i = 0; i < 40; i++) { tickMs(10000); await flush(); }
  assert.strictEqual(count(10000), 1, "still watching after 40 hidden ticks");
  assert.strictEqual(box.fetched.length, n);
  doc.hidden = false;
  for (let i = 0; i < 15; i++) { tickMs(10000); await flush(); }
  assert.strictEqual(box.fetched.length, n + 15, "15 visible tries");
  tickMs(10000); await flush();
  assert.strictEqual(count(10000), 0);
});

test("the doctor banner's Close with no version known stores nothing, and closes for this page load", async () => {
  const { box, list: slot, store } = page();
  box.upgrade = { report: null, job: null, boxed_sessions: 0, doctor_failures: DOCTOR };
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(slot), "After the upgrade, culibox doctor found problems:");
  btn(slot, "Close").click();
  assert.strictEqual(store.has(DOCTOR_KEY), false);
  assert.strictEqual(slot.hidden, true);
});

// ---- after the restart: doctor ----

test("after the restart: the new server's answer is fetched at once; the doctor's failures show as a banner with Close", async () => {
  const { box, list: slot, store, tickMs, count } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT); // the doctor has not finished yet
  tickMs(METAMS);
  await flush();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(count(10000), 1, "a short watch for the doctor's result");
  box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  tickMs(10000);
  await flush();
  assert.strictEqual(count(10000), 0, "found: the watch ends");
  const b = slot.children[0];
  assert.strictEqual(b.className, "notice is-amber is-wrap");
  assert.strictEqual(title(slot), "After the upgrade, culibox doctor found problems:");
  assert.deepStrictEqual(Array.from(slot.querySelectorAll("p")).map((p) => p.textContent), ["box image: older than this CuliBox wants", "VM: must be recreated"]);
  assert.deepStrictEqual(labels(slot), ["Close"]);
  btn(slot, "Close").click();
  assert.strictEqual(store.get(DOCTOR_KEY), "v0.62.0");
  assert.strictEqual(slot.hidden, true);
});

test("after the restart: a clean doctor shows nothing, and the watch ends after its tries", async () => {
  const { box, list: slot, tickMs, count } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.62.0" };
  box.upgrade = answer(CURRENT);
  tickMs(METAMS);
  await flush();
  for (let i = 0; i < 16; i++) { tickMs(10000); await flush(); }
  assert.strictEqual(count(10000), 0);
  assert.strictEqual(slot.hidden, true);
});

test("the doctor banner at page load; its Close is remembered across a reload and a later upgrade brings it back", async () => {
  const p = page();
  p.box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  p.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(p.list), "After the upgrade, culibox doctor found problems:");
  const q = page();
  q.store.set(DOCTOR_KEY, "v0.62.0");
  q.box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  q.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(q.list.hidden, true);
  const r = page();
  r.store.set(DOCTOR_KEY, "v0.61.0");
  r.box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  r.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(r.list.hidden, false);
});

// ---- the poll ----

test("the poll: the report at load and every 30 min, none while hidden; a failed fetch keeps the banner; a 404 shows nothing", async () => {
  const { box, doc, list: slot, timers, tickMs, count } = page();
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/upgrade").length, 1);
  assert.strictEqual(count(POLLMS), 1);
  box.upgradeBannerStart();
  assert.strictEqual(timers.size, 1, "a second start is a no-op");
  const shown = slot.children[0];
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/upgrade").length, 2);
  assert.strictEqual(slot.children[0], shown, "an unchanged banner is not rebuilt");
  doc.hidden = true;
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(box.fetched.filter((p) => p === "/api/upgrade").length, 2, "no fetch while hidden");
  doc.hidden = false;
  box.upgrade = err(500, "", "boom");
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(slot.children[0], shown, "a failed fetch keeps what it said");
  box.upgrade = answer(CURRENT);
  tickMs(POLLMS);
  await flush();
  assert.strictEqual(slot.hidden, true);
  const q = page();
  q.box.upgrade = err(404, "", "not found");
  q.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(q.list.hidden, true);
  assert.strictEqual(q.list.children.length, 0);
});

// ---- the phone ----

test("phone: one banner-row; the title toggles .banner-more; Upgrade… and What's new are inside it; Dismiss is in the row", async () => {
  const { box, slot } = page();
  box.phone = true;
  box.upgradeBannerStart();
  await flush();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(slot.querySelectorAll(".banner-row").length, 1);
  const tog = b.querySelector(".banner-tog");
  assert.strictEqual(tog.tag, "button");
  assert.strictEqual(tog.className, "banner-title banner-tog");
  assert.strictEqual(tog.textContent, T_OFFER);
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const more = b.querySelector(".banner-more");
  assert.strictEqual(tog.getAttribute("aria-controls"), more.getAttribute("id"));
  assert.deepStrictEqual(labels(more), ["Upgrade…"]);
  assert.strictEqual(more.querySelectorAll("a").length, 1);
  assert.deepStrictEqual(labels(b.querySelector(".banner-row")), [T_OFFER, "Dismiss"]);
  assert.strictEqual(slot.querySelectorAll(".banner-title").length, 1, "the title once");
  tog.click();
  assert.strictEqual(slot.children[0], b, "a toggle does not rebuild");
  assert.ok(b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "true");
  btn(more, "Upgrade…").click();
  await flush();
  assert.strictEqual(box.confirms.length, 1);
});

test("phone: cannot, failed, doctor and not back are rows too, the rest in .banner-more", async () => {
  const c = page();
  c.box.phone = true;
  c.box.upgrade = answer(CANNOT);
  c.box.upgradeBannerStart();
  await flush();
  assert.deepStrictEqual(labels(c.slot.querySelector(".banner-more")), ["Copy"]);
  assert.strictEqual(c.slot.querySelector(".banner-more code").textContent, CANNOT.setup_line);
  const f = page();
  f.box.phone = true;
  f.box.upgrade = answer(OFFER, FAILED);
  f.box.upgradeBannerStart();
  await flush();
  assert.deepStrictEqual(labels(f.slot.querySelector(".banner-row")), [title(f.slot), "Close"]);
  assert.deepStrictEqual(Array.from(f.slot.querySelectorAll(".banner-more p")).map((x) => x.textContent), ["GitHub did not answer. Nothing was changed.", "Log: /data/upgrade.log"]);
  const d = page();
  d.box.phone = true;
  d.box.upgrade = answer(CURRENT, null, { doctor_failures: DOCTOR });
  d.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(d.slot.querySelectorAll(".banner-more p").length, 2);
  assert.deepStrictEqual(labels(d.slot.querySelector(".banner-row")), [title(d.slot), "Close"]);
  const n = page();
  n.box.phone = true;
  n.box.upgrade = answer(OFFER, RESTARTING);
  n.box.upgradeBannerStart();
  await flush();
  n.fireTimeout(BACKMS);
  assert.deepStrictEqual(labels(n.slot.querySelector(".banner-more")), ["Copy"]);
  assert.strictEqual(n.box.fetched.filter((x) => x === "/api/upgrade").length, 1, "no phone poll of its own");
});

test("a server string that looks like markup in the phone's one row is text", async () => {
  const evil = "<img src=x onerror=1>";
  const { box, slot } = page();
  box.phone = true;
  box.upgrade = answer({ ...CANNOT, reason: evil });
  box.upgradeBannerStart();
  await flush();
  assert.strictEqual(slot.querySelector(".banner-more p").textContent, evil);
  assert.strictEqual(slot.querySelector("img"), null);
});

test("crossing the phone edge repaints from the last state with no new fetch", async () => {
  const { box, slot } = page();
  box.upgradeBannerStart();
  await flush();
  const n = box.fetched.length;
  assert.strictEqual(slot.querySelector(".banner-tog"), null);
  box.phone = true;
  box.upgradeBannerSync();
  assert.ok(slot.querySelector(".banner-tog"));
  box.phone = false;
  box.upgradeBannerSync();
  assert.strictEqual(slot.querySelector(".banner-tog"), null);
  assert.strictEqual(box.fetched.length, n);
});

// ---- the script itself ----

test("the module loads in a plain vm context with no require and no module; the constants are the brief's", () => {
  const { box, run } = page();
  for (const f of ["upgradeBannerModel", "upgradeBannerConfirm", "paintUpgradeBanner", "upgradeBannerStart", "upgradeBannerSync"]) {
    assert.strictEqual(typeof box[f], "function", f);
  }
  assert.strictEqual(run("UPGRADE_BANNER_POLL_MS"), POLLMS);
  assert.strictEqual(run("UPGRADE_BANNER_JOB_MS"), JOBMS);
  assert.strictEqual(run("UPGRADE_BANNER_BACK_MS"), BACKMS);
  assert.strictEqual(run("UPGRADE_BANNER_DISMISS_KEY"), KEY);
});

test("the script's exports are guarded like imagebanner.js", () => {
  const src = read("upgradebanner.js");
  assert.ok(/if \(typeof module !== "undefined" && module\.exports\) \{\s*module\.exports = \{ upgradeBannerModel, upgradeBannerConfirm, paintUpgradeBanner, upgradeBannerStart \};\s*\}/.test(src));
  const m = require("../static/upgradebanner.js");
  assert.strictEqual(typeof m.upgradeBannerModel, "function");
});

test("index.html loads the script directly before imagebanner.js and has the slot directly above the image banner's", () => {
  const html = read("index.html");
  assert.ok(html.includes('<script src="/upgradebanner.js"></script>\n  <script src="/imagebanner.js"></script>'));
  const i = html.indexOf('<div id="upgrade-banner-slot" hidden></div>');
  const j = html.indexOf('<div id="image-banner-slot" hidden></div>');
  assert.ok(i > 0 && j > i);
  assert.ok(!html.slice(i + 10, j).includes("<div id="), "nothing between the two slots but a comment");
});

test("app.js starts the upgrade banner directly before the image banner", () => {
  const app = read("app.js");
  const a = app.indexOf('if (typeof upgradeBannerStart === "function") upgradeBannerStart();');
  const b = app.indexOf('if (typeof imageBannerStart === "function") imageBannerStart();');
  assert.ok(a > 0 && b > a);
});

test("every CSS rule that lists #image-banner-slot also lists #upgrade-banner-slot, nested @media blocks included", () => {
  for (const f of ["desktop.css", "phone.css", "app.css"]) {
    const css = read(f).replace(/\/\*[\s\S]*?\*\//g, "");
    let seen = 0;
    // Each "}" ends a rule; the selector is the text before the last "{" of the chunk, so the first rule after an "@media ... {"
    // opening (chunk "@media x { sel { decls") is read too.
    for (const chunk of css.split("}")) {
      const parts = chunk.split("{");
      if (parts.length < 2) continue;
      const sel = parts[parts.length - 2];
      if (!sel.includes("#image-banner-slot")) continue;
      seen++;
      for (const part of sel.split(",")) {
        if (!part.includes("#image-banner-slot")) continue;
        const twin = part.replace("#image-banner-slot", "#upgrade-banner-slot").trim();
        assert.ok(sel.split(",").some((p) => p.trim() === twin), f + ": " + part.trim());
      }
    }
    if (f === "phone.css") assert.ok(seen >= 7, f + ": parsed " + seen + " image-banner rules");
    if (f === "desktop.css") assert.strictEqual(seen, 0, "the desktop draws a row, not a banner in the slot");
  }
});

// ---- the final review's fixes ----

// armedAt(box): records box.nowMs at each setTimeout, by timer id (the script looks setTimeout up on the global at each call).
function armedAt(box) {
  const at = new Map();
  const setT = box.setTimeout;
  box.setTimeout = (fn, ms) => { const id = setT(fn, ms); at.set(id, box.nowMs); return id; };
  return at;
}

test("restarting: an old server that still answers (it drains first) moves not back to 90 s after its LAST answer", async () => {
  const { box, list: slot, tickMs, timeouts, fireTimeout } = page();
  const at = armedAt(box);
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.61.0" }; // the old version answers for 80 s
  for (let i = 0; i < 40; i++) { box.nowMs += 2000; tickMs(METAMS); await flush(); }
  const last = box.nowMs;
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  box.meta = down(); // then nothing
  box.upgrade = down();
  box.nowMs = last + 2000; tickMs(METAMS); await flush();
  box.nowMs = last + 89999; box.upgradeBannerSync();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "not before 90 s after the last answer");
  assert.deepStrictEqual(Array.from(timeouts.entries()).map(([id, t]) => [t.ms, at.get(id)]), [[BACKMS, last]], "one back timer, armed at the last answer");
  box.nowMs = last + 90000; box.upgradeBannerSync();
  assert.ok(title(slot).startsWith("CuliBox has not come back"), "exactly 90 s after it");
  fireTimeout(BACKMS);
  assert.strictEqual(slot.querySelector("code").textContent, "mv -f /home/u/.local/bin/culibox.prev /home/u/.local/bin/culibox");
});

test("restarting: the old server's job answering again re-arms not back too (a restarting job seen after lost contact counts from then)", async () => {
  const { box, list: slot, tickMs } = page();
  box.upgrade = answer(OFFER, { ...RUNNING, step: "installing" });
  box.upgradeBannerStart();
  await flush();
  box.upgrade = down();
  box.meta = down();
  for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
  assert.strictEqual(title(slot), WAITING("5 s"));
  box.nowMs += 60000;
  box.upgrade = answer(OFFER, RESTARTING); // the old server, back for its grace: it answers with its job
  tickMs(JOBMS); await flush();
  const seen = box.nowMs;
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  box.upgrade = down();
  box.nowMs = seen + 89999; box.upgradeBannerSync();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "90 s from the restarting answer, not from the loss");
  box.nowMs = seen + 90000; box.upgradeBannerSync();
  assert.ok(title(slot).startsWith("CuliBox has not come back. Check the terminal it runs in, or the service log. The previous version is at "));
});

test("restarting: an old server that keeps answering for more than 5 min ends the wait; the job and the report decide", async () => {
  const { box, list: slot, tickMs, count, timeouts, run } = page();
  box.upgrade = answer(OFFER, RESTARTING);
  box.upgradeBannerStart();
  await flush();
  box.meta = { version: "v0.61.0" };
  for (let i = 0; i < 150; i++) { box.nowMs += 2000; tickMs(METAMS); await flush(); }
  assert.strictEqual(count(METAMS), 1, "5 min exactly: still waiting");
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…");
  box.nowMs += 2000; tickMs(METAMS); await flush();
  assert.strictEqual(count(METAMS), 0, "past 5 min: the wait ended");
  assert.strictEqual(timeouts.size, 0, "no not-back timer");
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "the job still says restarting");
  run("upgradeBannerFetch()"); await flush();
  assert.strictEqual(count(METAMS), 0, "the same job's answer does not begin the wait again");
  box.nowMs += 10 * 60 * 1000; box.upgradeBannerSync();
  assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", "never not back while it answers");
  box.upgrade = answer(OFFER, { ...RESTARTING, state: "failed", error: "Installed v0.62.0, but CuliBox could not restart itself (x). Restart CuliBox to finish." });
  run("upgradeBannerFetch()"); await flush();
  assert.ok(title(slot).startsWith("The upgrade to v0.62.0 failed: Installed v0.62.0"));
});

test("phone: running, waiting, restarting and not back without the rollback line have nothing to expand: a plain title, no toggle, no ▾", async () => {
  const setups = {
    running: async (p) => { p.box.upgrade = answer(OFFER, RUNNING); p.box.upgradeBannerStart(); await flush(); },
    waiting: async (p) => {
      p.box.upgrade = answer(OFFER, RUNNING); p.box.upgradeBannerStart(); await flush();
      p.box.upgrade = down();
      for (let i = 0; i < 3; i++) { p.tickMs(JOBMS); await flush(); }
    },
    restarting: async (p) => { p.box.upgrade = answer(OFFER, RESTARTING); p.box.upgradeBannerStart(); await flush(); },
    notback: async (p) => {
      p.box.upgrade = answer(OFFER, { id: 1, state: "restarting", target: "v0.62.0", started_ms: 1000, elapsed_ms: 1 });
      p.box.upgradeBannerStart(); await flush();
      p.fireTimeout(BACKMS);
    },
  };
  const titles = { running: "Upgrading to v0.62.0: Downloading (5 s)", waiting: WAITING("5 s"), restarting: "Restarting CuliBox v0.62.0…", notback: NOTBACK_LOST };
  for (const kind of Object.keys(setups)) {
    const p = page();
    p.box.phone = true;
    await setups[kind](p);
    const b = p.slot.children[0];
    assert.strictEqual(b.querySelector(".banner-tog"), null, kind + ": no toggle");
    assert.strictEqual(b.querySelector(".banner-more"), null, kind + ": no empty .banner-more");
    assert.strictEqual(b.querySelector("[aria-expanded]"), null, kind);
    assert.deepStrictEqual(labels(b), [], kind + ": no button at all");
    const t = b.querySelector(".banner-row .banner-title");
    assert.ok(t && t.tag === "div", kind + ": the title is plain text in the row");
    assert.strictEqual(t.textContent, titles[kind], kind);
  }
  // The running title still ticks in place.
  const r = page();
  r.box.phone = true;
  await setups.running(r);
  const b = r.slot.children[0];
  r.box.upgrade = answer(OFFER, { ...RUNNING, elapsed_ms: 7000 });
  r.tickMs(JOBMS); await flush();
  assert.strictEqual(r.slot.children[0], b, "not rebuilt");
  assert.strictEqual(title(r.slot), "Upgrading to v0.62.0: Downloading (7 s)");
});

test("phone: a failed upgrade's row says only that it failed; the error, Nothing was changed and the log are in .banner-more; the desktop is unchanged", async () => {
  const long = "download: the download failed: GET https://github.com/culiops/culibox/releases/download/v0.62.0/culibox_0.62.0_linux_amd64.tar.gz: 502 Bad Gateway";
  const f = page();
  f.box.phone = true;
  f.box.upgrade = answer(OFFER, { ...FAILED, error: long });
  f.box.upgradeBannerStart();
  await flush();
  const row = f.slot.querySelector(".banner-row");
  assert.strictEqual(row.querySelector(".banner-tog").textContent, "The upgrade to v0.62.0 failed.");
  assert.deepStrictEqual(labels(row), ["The upgrade to v0.62.0 failed.", "Close"]);
  assert.deepStrictEqual(Array.from(f.slot.querySelectorAll(".banner-more p")).map((x) => x.textContent), [long + ". Nothing was changed.", "Log: /data/upgrade.log"]);
  assert.strictEqual(f.slot.children[0].getAttribute("role"), "alert");
  const d = page();
  d.box.upgrade = answer(OFFER, { ...FAILED, error: long });
  d.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(title(d.list), "The upgrade to v0.62.0 failed: " + long + ". Nothing was changed.");
  assert.strictEqual(secondOf(d.list), "Log: /data/upgrade.log");
  // No error and nothing to say beyond it: a plain row with Close.
  const n = page();
  n.box.phone = true;
  n.box.upgrade = answer(OFFER, { id: 1, state: "failed", target: "v0.62.0", started_ms: 1000 });
  n.box.upgradeBannerStart();
  await flush();
  assert.strictEqual(n.slot.querySelector(".banner-tog"), null);
  assert.strictEqual(n.slot.querySelector(".banner-row .banner-title").textContent, "The upgrade to v0.62.0 failed.");
  assert.deepStrictEqual(labels(n.slot), ["Close"]);
});

test("failed: an error with no final period gets one before Nothing was changed", () => {
  const { box } = page();
  const t = (error, nothing) => box.upgradeBannerModel(st({ job: { ...FAILED, error, nothing_changed: nothing } }), null, 0).title;
  assert.strictEqual(t("checksum: the download does not match SHA256SUMS", true), "The upgrade to v0.62.0 failed: checksum: the download does not match SHA256SUMS. Nothing was changed.");
  assert.strictEqual(t("stale: the latest release is v0.63.0, not the confirmed v0.62.0", true), "The upgrade to v0.62.0 failed: stale: the latest release is v0.63.0, not the confirmed v0.62.0. Nothing was changed.");
  assert.strictEqual(t("It stopped.", true), "The upgrade to v0.62.0 failed: It stopped. Nothing was changed.");
  assert.strictEqual(t("Is GitHub down?", true), "The upgrade to v0.62.0 failed: Is GitHub down? Nothing was changed.");
  assert.strictEqual(t("It stopped!", true), "The upgrade to v0.62.0 failed: It stopped! Nothing was changed.");
  assert.strictEqual(t("install: cannot replace /x", false), "The upgrade to v0.62.0 failed: install: cannot replace /x");
  assert.strictEqual(t("", true), "The upgrade to v0.62.0 failed. Nothing was changed.");
});

test("a signed-out page (401 or 403 on the job poll) stops polling every second; a report fetch that shows the running job resumes it", async () => {
  for (const status of [401, 403]) {
    const { box, doc, tickMs, count } = page();
    box.upgrade = answer(OFFER, RUNNING);
    box.upgradeBannerStart();
    await flush();
    assert.strictEqual(count(JOBMS), 1);
    box.upgrade = err(status, "", "sign in");
    tickMs(JOBMS); await flush();
    assert.strictEqual(count(JOBMS), 0, status + ": the job poll stopped");
    tickMs(POLLMS); await flush(); // still signed out: the periodic fetch fails too
    assert.strictEqual(count(JOBMS), 0, status);
    box.upgrade = answer(OFFER, RUNNING); // signed in again
    tickMs(POLLMS); await flush();
    assert.strictEqual(count(JOBMS), 1, status + ": the periodic fetch resumed it");
    box.upgrade = err(status, "", "sign in");
    tickMs(JOBMS); await flush();
    assert.strictEqual(count(JOBMS), 0);
    box.upgrade = answer(OFFER, RUNNING);
    doc.hidden = true;
    becomeVisible(doc);
    await flush();
    assert.strictEqual(count(JOBMS), 1, status + ": the tab becoming visible resumed it");
  }
});

test("the 5 min cap counts from the first restarting answer, not from a lost-contact start: an old server back after 6 min still gets its wait", async () => {
  for (const first of ["job", "meta"]) {
    const { box, list: slot, tickMs, count, timeouts } = page();
    box.upgrade = answer(OFFER, { ...RUNNING, step: "installing" });
    box.upgradeBannerStart();
    await flush();
    box.upgrade = down();
    box.meta = down();
    for (let i = 0; i < 3; i++) { tickMs(JOBMS); await flush(); }
    assert.strictEqual(title(slot), WAITING("5 s"), first);
    box.nowMs += 6 * 60 * 1000; // six minutes with no answer at all
    if (first === "meta") { // the old server's /api/meta answers before its job does
      box.meta = { version: "v0.61.0" };
      tickMs(METAMS); await flush();
      assert.strictEqual(count(METAMS), 1, first + ": the old version answering a lost-contact wait does not end it");
      box.meta = down();
    }
    box.upgrade = answer(OFFER, RESTARTING); // the first answer that says restarting
    tickMs(JOBMS); await flush();
    assert.strictEqual(title(slot), "Restarting CuliBox v0.62.0…", first);
    assert.strictEqual(count(METAMS), 1, first + ": the meta poll goes on");
    assert.strictEqual(timeouts.size, 1, first + ": the not-back timer runs");
    box.nowMs += 30000; // the new server is up 30 s later
    box.meta = { version: "v0.62.0" };
    box.upgrade = answer(CURRENT);
    tickMs(METAMS); await flush();
    assert.strictEqual(slot.hidden, true, first + ": back, the banner clears");
  }
});

// The list folds plain rows past the fourth (sidenotices.js): a run that goes and one that failed say so, and stay.
test("desktop row: running and restarting say running, failed says failed, an offer says neither", async () => {
  const flags = async (job) => {
    const p = page();
    const sent = [];
    p.box.upgrade = answer(OFFER, job);
    const real = p.box.noticeSet;
    p.box.noticeSet = (id, row) => { if (row) sent.push(row); real(id, row); };
    p.box.upgradeBannerStart();
    await flush();
    const r = sent[sent.length - 1];
    return [!!r.running, !!r.failed];
  };
  assert.deepStrictEqual(await flags(RESTARTING), [true, false]);
  assert.deepStrictEqual(await flags(FAILED), [false, true]);
  assert.deepStrictEqual(await flags(undefined), [false, false]);
});
