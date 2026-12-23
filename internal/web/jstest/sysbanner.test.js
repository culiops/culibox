"use strict";
// Plan 7 Task 7 (#177): the system banner painter (sysbanner.js) over the real notifymodel.js, the stale-list
// class, the rail marker, and the app.js wiring pins (sys record, 401, version, visibility, R18).
// Fixtures use made-up names.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");
const { noticeDom, loadNotices, readRow, labelsOf, buttonOf } = require("./noticepage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const T = 9000000;
const nm = require("../static/notifymodel.js");

function page(sysOver, over) {
  const doc = { activeElement: null, hidden: false, addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const notices = noticeDom(doc);
  const list = doc.createElement("ul");
  const rail = doc.createElement("nav");
  const box = Object.assign({
    ...iconStubs(() => doc.createElement("svg")),
    document: doc, window: { innerWidth: 1280, location: { href: "", reload() { box.calls.reload++; } } }, console, Date, Math,
    els: { "side-notices": notices, sessions: list, rail48: rail }, calls: { retry: 0, reload: 0, rail: 0, toggle: 0 }, phone: false,
    now: T,
    sys: Object.assign({ lastOkAt: T - 1000, failSince: null, signedOut: false, hiddenSince: null, paused: false,
      bootVersion: "v0.24.2", version: "v0.24.2", dismissedVersion: "" }, sysOver || {}),
    mobileActive: () => box.phone,
    versionLabel: (v) => v,
    refreshSessions: () => { box.calls.retry++; },
    renderRail48: () => { box.calls.rail++; },
    toggleSidebar: () => { box.calls.toggle++; },
  }, over || {});
  doc.getElementById = (id) => box.els[id] || null;
  box.document = doc;
  box.globalThis = box;
  const ctx = vm.createContext(box);
  box.run = (src) => vm.runInContext(src, ctx);
  // Date.now follows box.now so the clock is fake
  vm.runInContext("Date = { now: () => now, parse: globalThis.__parse };", Object.assign(ctx, { __parse: Date.parse }));
  loadNotices(ctx);
  for (const f of ["notifymodel.js", "sysbanner.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, doc, notices, list, rail };
}
const texts = (n) => n.textContent;

test("banner: nothing while polls are fine; no row and the list is not stale", () => {
  const { box, notices, list } = page();
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, true);
  assert.strictEqual(readRow(notices, "system"), null);
  assert.strictEqual(list.classList.contains("sess-stale"), false);
});

test("banner: can't reach is a plain row with wifi-off, the age and Retry now; rows go stale", () => {
  const { box, notices, list } = page({ lastOkAt: T - 14000, failSince: T - 11000 });
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, false);
  const r = readRow(notices, "system");
  assert.strictEqual(r.tone, "plain");
  assert.strictEqual(r.role, "status");
  assert.strictEqual(r.text, "Can’t reach CuliBox");
  assert.strictEqual(r.second, "Retrying every 3 s. Last update 14 s ago; the list below is from then.");
  assert.strictEqual(r.el.querySelector(".nsecond").getAttribute("aria-live"), "off", "the age ticks without being read out again");
  assert.deepStrictEqual(labelsOf(notices), ["Retry now"]);
  assert.strictEqual(list.classList.contains("sess-stale"), true);
  r.action.click();
  assert.strictEqual(box.calls.retry, 1);
});

test("banner: the age moves in place (same element and key) as the clock runs", () => {
  const { box, notices } = page({ lastOkAt: T - 14000, failSince: T - 11000 });
  box.sysBannerSync();
  const el = notices.querySelector(".nrow");
  box.now = T + 6000;
  box.sysBannerSync();
  assert.strictEqual(notices.querySelector(".nrow"), el, "not rebuilt");
  assert.match(readRow(notices, "system").second, /Last update 20 s ago/);
});

test("banner: signed out has Sign in again that goes to /login?reason=expired", () => {
  const { box, notices, list } = page({ signedOut: true });
  box.sysBannerSync();
  const r = readRow(notices, "system");
  assert.strictEqual(r.text, "Signed out");
  assert.strictEqual(r.action.textContent, "Sign in again");
  assert.strictEqual(r.more, null);
  r.action.click();
  assert.strictEqual(box.window.location.href, "/login?reason=expired");
  assert.strictEqual(list.classList.contains("sess-stale"), true);
});

test("banner: updated has Reload (only on click) and a menu row that hides it until a different version", () => {
  const { box, notices, list } = page({ version: "v0.25.0" });
  box.sysBannerSync();
  const r = readRow(notices, "system");
  assert.strictEqual(r.text, "CuliBox was updated to v0.25.0");
  assert.strictEqual(list.classList.contains("sess-stale"), false, "the update does not stale the rows");
  assert.strictEqual(box.calls.reload, 0, "never automatic");
  assert.deepStrictEqual(labelsOf(notices), ["Reload", "Hide until the next update"]);
  buttonOf(notices, "Reload").click();
  assert.strictEqual(box.calls.reload, 1);
  buttonOf(notices, "Hide until the next update").click();
  assert.strictEqual(notices.hidden, true);
  assert.strictEqual(box.sys.dismissedVersion, "v0.25.0");
  box.sys.version = "v0.25.1";
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, false);
});

test("banner: paused shows the one line and no buttons; the next OK poll clears it", () => {
  const { box, notices } = page({ paused: true });
  box.sysBannerSync();
  assert.strictEqual(readRow(notices, "system").text, "Paused while this tab was hidden · updating…");
  assert.deepStrictEqual(labelsOf(notices), []);
  box.sys.paused = false;
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, true);
});

test("banner: a phone width builds nothing and clears the stale class", () => {
  const { box, notices, list } = page({ signedOut: true }, { phone: true });
  box.sysBannerSync();
  assert.strictEqual(notices.children.length, 0);
  assert.strictEqual(list.classList.contains("sess-stale"), false);
});

test("rail marker: one 32px button, named by the banner title, neutral hollow dot, opens the sidebar", () => {
  const { box } = page({ signedOut: true });
  const mk = box.sysRailMarkerModel();
  assert.strictEqual(mk.title, "Signed out");
  const el = box.sysRailMarkerEl(mk);
  assert.strictEqual(el.className, "ri ri-banner");
  assert.strictEqual(el.attrs["aria-label"], "Signed out");
  assert.strictEqual(el.title, "Signed out");
  assert.strictEqual(el.querySelector(".dot").className, "dot dot-detached");
  el.click();
  assert.strictEqual(box.calls.toggle, 1);
  assert.strictEqual(page().box.sysRailMarkerModel(), null);
});

test("rail: a change of banner asks the rail to repaint once, not on every poll", () => {
  const { box } = page({ signedOut: true });
  box.sysBannerSync(); box.sysBannerSync(); box.sysBannerSync();
  assert.strictEqual(box.calls.rail, 1);
  box.sys.signedOut = false;
  box.sysBannerSync();
  assert.strictEqual(box.calls.rail, 2);
});

// --- app.js wiring pins ----------------------------------------------------------------------------------
const app = read("app.js");
test("app.js: any api() 401 marks signed out; a poll that lands clears signed out and paused", () => {
  assert.match(app, /const res = await fetch\(path, opts\);\n\s+if \(res\.status === 401\) sysNoteSignedOut\(\);/);
  assert.match(app, /function sysPollOk\(\) \{[^}]*sys\.signedOut = false; sys\.paused = false;/);
});
test("app.js: the version is first seen in initEnv and compared on the 30 s tick", () => {
  assert.match(app, /sysSeeVersion\(meta && meta\.version\);/);
  assert.match(app, /const m = await api\("\/api\/meta"\);\n\s+sysSeeVersion\(m && m\.version\);/);
});
test("app.js: a tab hidden 30 s or more pauses on return and polls at once; the signal repaints the banner", () => {
  assert.match(app, /document\.addEventListener\("visibilitychange"/);
  assert.match(app, /const step = sysVisibilityStep\(sys, document\.hidden, Date\.now\(\)\);[\s\S]*?if \(!step\.poll\) return;[\s\S]*?refreshSessions\(\);/);
  assert.match(app, /faviconIcon = st\.icon;\n\s+\}\n\s+if \(typeof sysBannerSync === "function"\) sysBannerSync\(\);/);
});

test("rail: #rail48 wears sess-stale with the list and loses it when the poll lands", () => {
  const { box, rail, list } = page({ lastOkAt: T - 14000, failSince: T - 11000 });
  box.sysBannerSync();
  assert.strictEqual(rail.classList.contains("sess-stale"), true);
  assert.strictEqual(list.classList.contains("sess-stale"), true);
  box.sys.failSince = null; box.sys.lastOkAt = T;
  box.sysBannerSync();
  assert.strictEqual(rail.classList.contains("sess-stale"), false);
  const u = page({ version: "v9" });
  u.box.sysBannerSync();
  assert.strictEqual(u.rail.classList.contains("sess-stale"), false, "an update does not stale the rail");
  const ph = page({ signedOut: true }, { phone: true });
  ph.box.sysBannerSync();
  assert.strictEqual(ph.rail.classList.contains("sess-stale"), false);
});

test("sysVisibilityStep: hidden records when; 29.9 s away does not pause, 30 s does and asks for a poll", () => {
  const s0 = { hiddenSince: null, paused: false };
  const h = nm.sysVisibilityStep(s0, true, 1000);
  assert.deepStrictEqual(h, { hiddenSince: 1000, paused: false, poll: false });
  assert.strictEqual(nm.sysVisibilityStep({ hiddenSince: 1000, paused: false }, true, 5000).hiddenSince, 1000, "a repeat keeps the first time");
  assert.deepStrictEqual(nm.sysVisibilityStep({ hiddenSince: 1000, paused: false }, false, 1000 + 29900), { hiddenSince: null, paused: false, poll: false });
  assert.deepStrictEqual(nm.sysVisibilityStep({ hiddenSince: 1000, paused: false }, false, 1000 + 30000), { hiddenSince: null, paused: true, poll: true });
  assert.deepStrictEqual(nm.sysVisibilityStep({ hiddenSince: null, paused: false }, false, 5), { hiddenSince: null, paused: false, poll: false });
});

test("paused clears on the next OK poll (sysPollOk) and the banner follows", () => {
  assert.match(app, /function sysPollOk\(\) \{[^}]*sys\.paused = false;/);
  const { box, notices } = page({ paused: true });
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, false);
  box.sys.paused = false; // what sysPollOk does
  box.sysBannerSync();
  assert.strictEqual(notices.hidden, true);
});

// --- R27: refreshSessions' failure path (the real function, lifted) ---------------------------------------
function liftFn(name) {
  const at = app.indexOf((name === "refreshSessionsRun" ? "async function " : "function ") + name + "(");
  assert.ok(at >= 0, name);
  return app.slice(at, app.indexOf("\n}\n", at) + 2);
}
function failing(over, sysOver) {
  const p = page(Object.assign({ lastOkAt: T - 20000, failSince: T - 17000 }, sysOver || {}), Object.assign({
    deadlineSignal: () => undefined, SESSIONS_DEADLINE_MS: 10000, $: (id) => p.box.els[id] || null, sessionsLoaded: false, editing: false, replyFocused: false, storeUnlockFocused: () => false,
    api: () => Promise.reject(Object.assign(new Error("Failed to fetch"), {})),
    signalAttention: () => { p.box.sysBannerSync(); },
  }, over || {}));
  const row = p.doc.createElement("li"); row.className = "drow"; row.textContent = "gap-sh2";
  p.list.replaceChildren(row);
  p.box.run(liftFn("emptyLi") + liftFn("sysPollFailed") + liftFn("refreshSessionsRun") + "var refreshSessions = refreshSessionsRun;");
  return Object.assign(p, { row });
}
test("R27: desktop + loaded + fetch rejects -> the last-known rows stay, marked sess-stale once offline", async () => {
  const p = failing({ sessionsLoaded: true });
  assert.strictEqual(await p.box.refreshSessions(), null);
  assert.deepStrictEqual(p.list.children, [p.row]);
  assert.strictEqual(p.list.classList.contains("sess-stale"), true);
  assert.strictEqual(p.rail.classList.contains("sess-stale"), true);
});
test("R27: a real 401 keeps the rows too, signed out", async () => {
  const p = failing({ sessionsLoaded: true, api: () => Promise.reject(Object.assign(new Error("Unauthorized"), { status: 401 })) }, { lastOkAt: T - 1000, failSince: null });
  await p.box.refreshSessions();
  assert.deepStrictEqual(p.list.children, [p.row]);
  assert.strictEqual(p.box.sys.signedOut, true);
  assert.strictEqual(p.list.classList.contains("sess-stale"), true);
});
test("R27: desktop before the first list -> the Error line as today", async () => {
  const p = failing({ sessionsLoaded: false });
  await p.box.refreshSessions();
  assert.strictEqual(p.list.children.length, 1);
  assert.strictEqual(p.list.children[0].textContent, "Error: Failed to fetch");
});
test("R27: phone -> the Error line as today, even after a list loaded", async () => {
  const p = failing({ sessionsLoaded: true, phone: true });
  await p.box.refreshSessions();
  assert.strictEqual(p.list.children[0].textContent, "Error: Failed to fetch");
  assert.strictEqual(p.list.classList.contains("sess-stale"), false);
});

// #168 S2: the banner glyphs. wifi-off and log-in are the row's icon (the buttons stay words); paused and updated, which
// have no glyph of their own, take the row's default.
test("banner glyphs: ICON_SYS_BANNER is the status map's wifi-off and log-in, and nothing for paused or updated", () => {
  const { ICON_SYS_BANNER, ICON_STATUS } = require("../static/iconmap.js");
  assert.deepStrictEqual({ ...ICON_SYS_BANNER }, { unreachable: ICON_STATUS.unreachable, signedout: ICON_STATUS["signed-out"] });
  assert.equal(ICON_SYS_BANNER.unreachable, "wifi-off");
  assert.equal(ICON_SYS_BANNER.signedout, "log-in");
  assert.ok(Object.isFrozen(ICON_SYS_BANNER));
});

test("banner glyphs: unreachable's row icon is wifi-off and signed out's is log-in; their buttons stay words", () => {
  const un = page({ lastOkAt: T - 14000, failSince: T - 11000 });
  un.box.sysBannerSync();
  assert.strictEqual(readRow(un.notices, "system").icon, "wifi-off");
  const so = page({ signedOut: true });
  so.box.sysBannerSync();
  const r = readRow(so.notices, "system");
  assert.strictEqual(r.icon, "log-in");
  assert.strictEqual(r.action.textContent, "Sign in again");
  assert.strictEqual(r.action.dataset.act, "signin");
  assert.strictEqual(r.action.querySelectorAll("svg").length, 0);
});

test("banner glyphs: paused and updated take the row's default icon", () => {
  const paused = page({ paused: true });
  paused.box.sysBannerSync();
  assert.strictEqual(readRow(paused.notices, "system").icon, "refresh-cw");
  const upd = page({ version: "v0.25.0" });
  upd.box.sysBannerSync();
  assert.strictEqual(readRow(upd.notices, "system").icon, "refresh-cw");
});
