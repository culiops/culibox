"use strict";
// #257: a session action (End, Restart, Interrupt, Bring work home, + Shell) gives up after a bounded time. The row leaves
// its pending state, the user gets the standard "Could not <verb>." with Copy details, and a late server success changes
// nothing in the page: the next poll shows the truth. app.js cannot be require()d (it needs a DOM), so the real functions
// are lifted into a vm with a fake clock and a fetch that hangs, the way sessions-poll.test.js and toast-wiring.test.js do.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { toastFailText } = require("../static/toaststack.js");
const nm = require("../static/notifymodel.js");
const { notHomeNotFF, notHomeOverwriteAsk } = require("../static/workhome.js");
const { spawnNextKind, spawnNextControl, spawnRestartRefusalLine } = require("../static/spawnform.js");
const { withDeadline, actionTimeoutError, ACTION_TIMEOUT_MS, ACTION_SLOW_TIMEOUT_MS } = require("../static/deadline.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");
const DEADLINE = read("deadline.js").replace(/if \(typeof module[\s\S]*$/, "");

function fnSrc(name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(APP);
  assert.ok(m, name + " not found in app.js");
  const open = APP.indexOf("{", APP.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return APP.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}
const tick = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r)); };

// A fake clock: setTimeout/clearTimeout the code under test calls, and advance(ms) to run what came due.
function clock() {
  let now = 0, id = 0;
  const timers = new Map();
  return {
    setTimeout(fn, ms) { timers.set(++id, { at: now + ms, fn }); return id; },
    clearTimeout(i) { timers.delete(i); },
    get open() { return timers.size; },
    async advance(ms) {
      now += ms;
      for (const [i, t] of [...timers]) if (t.at <= now) { timers.delete(i); t.fn(); }
      await tick();
    },
  };
}

// A fetch that never answers on its own. Each call is kept: `answer` is the server's late reply, `aborted` says whether the
// page took the request back.
function hungFetch() {
  const calls = [];
  const fetch = (url, opts) => new Promise((resolve, reject) => {
    const c = { url, opts, aborted: false, answer: resolve };
    calls.push(c);
    opts.signal.addEventListener("abort", () => { c.aborted = true; reject(Object.assign(new Error("The operation was aborted."), { name: "AbortError" })); });
  });
  return { fetch, calls };
}

// --- deadline.js ---------------------------------------------------------------------------------------------------

test("withDeadline: a hung request is aborted and rejects with the timeout error at the deadline, not before", async () => {
  const clk = clock();
  const g = { AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout };
  let signal = null;
  const p = withDeadline(60000, (s) => { signal = s; return new Promise(() => {}); }, g);
  let settled = null;
  p.then((v) => { settled = ["ok", v]; }, (e) => { settled = ["err", e]; });
  await clk.advance(59999);
  assert.strictEqual(settled, null, "still waiting one millisecond before the deadline");
  assert.strictEqual(signal.aborted, false);
  await clk.advance(1);
  assert.strictEqual(signal.aborted, true, "the request is taken back");
  assert.strictEqual(settled[0], "err");
  assert.strictEqual(settled[1].timedOut, true);
  assert.strictEqual(settled[1].message, "The server did not answer within 60 s.");
  assert.strictEqual(settled[1].status, undefined, "no status: toastFailText words it as the standard sentence");
});

test("withDeadline: a fetch that rejects with its AbortError the moment it is aborted still surfaces as the timeout", async () => {
  const clk = clock();
  const g = { AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout };
  const p = withDeadline(1000, (signal) => new Promise((_, reject) => signal.addEventListener("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" })))), g);
  let err = null;
  p.catch((e) => { err = e; });
  await clk.advance(1000);
  assert.strictEqual(err && err.timedOut, true, "the caller sees the timeout, not the AbortError");
});

test("withDeadline: a request that ignores the signal still releases its caller", async () => {
  const clk = clock();
  const g = { AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout };
  let err = null;
  withDeadline(1000, () => new Promise(() => {}), g).catch((e) => { err = e; });
  await clk.advance(1000);
  assert.strictEqual(err && err.timedOut, true);
});

test("withDeadline: an answer in time (or a refusal) passes through and the timer ends with it", async () => {
  const clk = clock();
  const g = { AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout };
  assert.strictEqual(await withDeadline(1000, async () => "done", g), "done");
  assert.strictEqual(clk.open, 0, "no timer left behind");
  const refusal = Object.assign(new Error("no such session"), { status: 404 });
  await assert.rejects(withDeadline(1000, async () => { throw refusal; }, g), (e) => e === refusal && !e.timedOut);
  assert.strictEqual(clk.open, 0);
  await assert.rejects(withDeadline(1000, () => { throw refusal; }, g), (e) => e === refusal, "a run that throws at once is a rejection too");
});

test("withDeadline: the late answer after the deadline changes nothing (no unhandled rejection, no second result)", async () => {
  const clk = clock();
  const g = { AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout };
  let answer;
  const results = [];
  withDeadline(1000, () => new Promise((r) => { answer = r; }), g).then((v) => results.push(["ok", v]), (e) => results.push(["err", e.timedOut]));
  await clk.advance(1000);
  answer("too late");
  await tick();
  assert.deepStrictEqual(results, [["err", true]]);
});

test("the bounds: End, interrupt and bring-home wait a minute; a restart or a new shell, which may start the box, two", () => {
  assert.strictEqual(ACTION_TIMEOUT_MS, 60000);
  assert.strictEqual(ACTION_SLOW_TIMEOUT_MS, 120000);
  assert.strictEqual(actionTimeoutError(120000).message, "The server did not answer within 120 s.");
});

test("the timeout error reads as the standard sentence with the raw text behind Copy details", () => {
  assert.deepStrictEqual(toastFailText("end docs", actionTimeoutError(60000)), { text: "Could not end docs.", detail: "The server did not answer within 60 s." });
});

// --- app.js, lifted ------------------------------------------------------------------------------------------------

function page(over) {
  const clk = clock();
  const hang = hungFetch();
  const out = { toasts: [], refreshes: 0, closed: [], pending: [] };
  const ctx = vm.createContext(Object.assign({
    AbortController, setTimeout: clk.setTimeout, clearTimeout: clk.clearTimeout, Promise: global.Promise, Date, Object, Error,
    encodeURIComponent, JSON, fetch: hang.fetch,
    sysNoteSignedOut() {},
    ACTION_TIMEOUT_MS, ACTION_SLOW_TIMEOUT_MS,
    lastSessions: [{ id: "s1", name: "docs" }],
    replyDrafts: new Map(), seatTook() {}, killing: new Set(), endedByMe: new Map(), restartedByMe: new Set(), endedMark: (m, id, t) => m.set(id, t),
    refreshSessions: async () => { out.refreshes++; },
    pendingToast: (text) => { out.pending.push(["pending", text]); return (r) => out.pending.push(["done", JSON.parse(JSON.stringify(r || null))]); },
    toastFailText, showToast: (msg, opts) => out.toasts.push([msg, JSON.parse(JSON.stringify(opts || {}))]),
    closeTerminal: (id) => out.closed.push(id), keysHeld: () => () => null, keysBack() {}, terminalTabFor: () => null, cells: [],
    actionFailText: (a, s) => a + " failed (" + s + ").",
    spawnRefusedUnavailable: () => false, refreshStore() {},
    profiles: [], notHomeNotFF, notHomeOverwriteAsk,
    askChoice: async (opts) => { out.asked = (out.asked || []).concat([opts]); return out.answer || "cancel"; },
    // #425: a Restart refusal's next step (the real pure functions; the page's helpers that touch the DOM or the network are stubs)
    spawnNextKind, spawnNextControl, spawnRestartRefusalLine, spawnRestartCommand: async () => "", spawnNextDeps: (o) => o,
    spawnNextRun: async (ctl, deps) => { out.ran = (out.ran || []).concat([[ctl.act, deps]]); }, restartSession: () => {}, window: { open() {} },
  }, over));
  const src = [DEADLINE, fnSrc("api"), fnSrc("apiRun"), fnSrc("postSessionAction"), fnSrc("showActionTimeout"), fnSrc("actionSubject"),
    fnSrc("killSession"), fnSrc("restartSessionRun"), fnSrc("interruptSession"), fnSrc("bringHomeNow")].join("\n");
  new vm.Script(src + "\nObject.assign(globalThis, { api, postSessionAction, killSession, restartSessionRun, interruptSession, bringHomeNow });").runInContext(ctx);
  return { ctx, clk, hang, out };
}

test("End: a DELETE that never answers ends in the standard error; the row is no longer 'ending…' and the poll repaints", async () => {
  const { ctx, clk, hang, out } = page();
  const done = ctx.killSession("s1");
  await tick();
  assert.strictEqual(ctx.killing.has("s1"), true, "the row says 'ending…' while it waits");
  assert.strictEqual(hang.calls.length, 1);
  assert.deepStrictEqual([hang.calls[0].url, hang.calls[0].opts.method], ["/api/sessions/s1", "DELETE"]);
  await clk.advance(59999);
  assert.strictEqual(ctx.killing.has("s1"), true);
  await clk.advance(1);
  await done;
  assert.strictEqual(hang.calls[0].aborted, true);
  assert.strictEqual(ctx.killing.has("s1"), false, "killing is cleared: no reload needed");
  assert.strictEqual(ctx.endedByMe.has("s1"), true, "the mark stays: if the DELETE finishes late, the poll must not announce 'Ended' for it");
  assert.deepStrictEqual(out.pending[1], ["done", {
    msg: "End failed: The server did not answer within 60 s.",
    opts: { error: true, human: "Could not end docs.", detail: "The server did not answer within 60 s." },
  }], "the pending toast becomes the error (desktop: the sentence and Copy details; phone: the raw line)");
  assert.deepStrictEqual(out.toasts, [], "no second toast: the pending entry became it");
  assert.deepStrictEqual(out.closed, [], "the terminal stays: the session may still be running");
  assert.strictEqual(out.refreshes >= 2, true, "one refresh before the request, one after the timeout: the next poll shows the truth");
});

test("End: a late success after the timeout is silent; nothing in the page is changed by it", async () => {
  const { ctx, clk, hang, out } = page();
  const done = ctx.killSession("s1");
  await tick();
  await clk.advance(ACTION_TIMEOUT_MS);
  await done;
  const before = JSON.stringify([out.toasts, out.pending, out.closed, out.refreshes, [...ctx.killing]]);
  hang.calls[0].answer({ ok: true, status: 204, json: async () => null });
  await tick();
  assert.strictEqual(JSON.stringify([out.toasts, out.pending, out.closed, out.refreshes, [...ctx.killing]]), before);
});

// What the 3 s poll hands notifyStep: endedLive(endedByMe, now) as the ids this client ended.
const ON = { master: true, block: true, done: true, ended: true, message: false };
function pollNotes(ctx, before, after, now) {
  const c = (n) => ({ now: n, focused: false, prefs: ON, endedByMe: nm.endedLive(ctx.endedByMe, n) });
  const seed = nm.notifyStep(null, before, c(now));
  return nm.notifyStep(seed.next, after, c(now + 3000)).notes;
}

test("End: a late success after the timeout gives no 'Ended' notification; a refusal does not keep the mark", async () => {
  const live = [{ id: "s1", name: "docs", activity: "working" }];
  const { ctx, clk, hang } = page();
  const done = ctx.killSession("s1");
  await tick();
  await clk.advance(ACTION_TIMEOUT_MS);
  await done;
  hang.calls[0].answer({ ok: true, status: 204, json: async () => null }); // the server finished after the page gave up
  await tick();
  const t = Date.now();
  assert.deepStrictEqual(pollNotes(ctx, live, [], t), [], "the session is gone from the next poll, and the user ended it: nothing to announce");
  assert.deepStrictEqual(pollNotes(ctx, live, [{ id: "s1", name: "docs", activity: "exited", exited: true, status: "exited" }], t), []);
  // The mark is not forever: ten minutes on, an end nobody here asked for notifies again.
  assert.strictEqual(pollNotes(ctx, live, [], t + 10 * 60 * 1000).length, 1);
  // Control: a refusal (the session is still running) drops the mark, so a later end by someone else notifies.
  const r = page();
  const k = r.ctx.killSession("s1");
  await tick();
  r.hang.calls[0].answer({ ok: false, status: 500, statusText: "x", headers: { get: () => "" }, json: async () => ({ error: "kill failed" }) });
  await k;
  assert.strictEqual(r.ctx.endedByMe.has("s1"), false);
  assert.strictEqual(pollNotes(r.ctx, live, [], Date.now()).length, 1);
});

test("Restart: a late success after the timeout gives no 'Ended' notification for the old session", async () => {
  const live = [{ id: "s1", name: "docs", activity: "working" }];
  const { ctx, clk, hang } = page();
  const done = ctx.restartSessionRun({ id: "s1", name: "docs" });
  await tick();
  await clk.advance(ACTION_SLOW_TIMEOUT_MS);
  await done;
  hang.calls[0].answer({ ok: true, status: 200, json: async () => ({ id: "s2" }) });
  await tick();
  assert.deepStrictEqual(pollNotes(ctx, live, [{ id: "s1", name: "docs", activity: "exited", exited: true, status: "exited" }, { id: "s2", name: "docs", activity: "working" }], Date.now()), []);
});

test("End: a server that answers in time is unchanged: no timer left, the same result", async () => {
  const { ctx, clk, hang, out } = page();
  const done = ctx.killSession("s1");
  await tick();
  hang.calls[0].answer({ ok: true, status: 204, json: async () => null });
  await done;
  assert.strictEqual(clk.open, 0);
  assert.deepStrictEqual(out.pending[1], ["done", { msg: "Ended docs", opts: { desktopOnly: true } }]);
  assert.deepStrictEqual(out.closed, ["s1"]);
});

test("End: a refusal is still the refusal, not a timeout", async () => {
  const { ctx, hang, out } = page();
  const done = ctx.killSession("s1");
  await tick();
  hang.calls[0].answer({ ok: false, status: 500, statusText: "x", headers: { get: () => "" }, json: async () => ({ error: "kill failed" }) });
  await done;
  assert.deepStrictEqual(out.pending[1][1].opts, { error: true, human: "Could not end docs.", detail: "kill failed (HTTP 500)" });
});

test("Restart: a POST that never answers is 'Could not restart <name>.' with Copy details; the restart is not claimed or denied", async () => {
  const { ctx, clk, hang, out } = page();
  const done = ctx.restartSessionRun({ id: "s1", name: "docs" });
  await tick();
  assert.deepStrictEqual([hang.calls[0].url, hang.calls[0].opts.method], ["/api/sessions/s1/restart", "POST"]);
  await clk.advance(ACTION_TIMEOUT_MS);
  assert.strictEqual(hang.calls[0].aborted, false, "a restart may be starting a box: it gets the longer bound");
  await clk.advance(ACTION_SLOW_TIMEOUT_MS - ACTION_TIMEOUT_MS);
  await done;
  assert.strictEqual(hang.calls[0].aborted, true);
  assert.deepStrictEqual(out.toasts, [["Could not restart docs.", { error: true, detail: "The server did not answer within 120 s." }]]);
  assert.strictEqual(ctx.endedByMe.has("s1"), true, "the old session's exit stays ours: no 'Ended' notification if the restart lands late");
  assert.strictEqual(ctx.restartedByMe.has("s1"), false, "the page does not claim a restart it never saw");
  assert.strictEqual(out.refreshes, 1, "the poll shows the new session if the server did restart it");
  assert.deepStrictEqual(out.closed, []);
});

// restartPage: a page with half-typed replies, on the real sessionseat.js: `poll` is what a session list does to it. s1 and n1 are on one
// seat: n1 is s1, started again.
function restartPage(drafts) {
  const S1 = { id: "s1", name: "docs", seat: "s1@1000", created: "2026-12-30T08:00:00Z" };
  const N1 = { ...S1, id: "n1", created: "2026-12-30T09:00:00Z" };
  const OTHER = { id: "other", seat: "other@1000", created: "2026-12-30T08:00:00Z" };
  const p = page({
    replyDrafts: new Map(drafts), lastSessions: [S1, OTHER], openTerminal() {}, restartNotice: () => "", console,
    drawerState: { open: null, sessionId: null, pinned: false }, drawerHeld: null, dockFullAt: null, dockFullLeft: null, dockFullFrom: null,
    dockLeftPrune() {}, ftLeftPrune() {}, dkcTopsPrune() {},
  });
  vm.runInContext([read("sessionseat.js"), fnSrc("drawerTook"), fnSrc("drawerRefTook"), fnSrc("pruneKept")].join("\n"), p.ctx);
  p.poll = (...list) => { p.ctx.lastSessions = list; p.ctx.seatSync(p.ctx.lastSessions); p.ctx.pruneKept(); return p.drafts(); };
  p.drafts = () => JSON.parse(JSON.stringify([...p.ctx.replyDrafts]));
  p.answer = () => p.hang.calls[0].answer({ ok: true, status: 200, json: async () => N1 });
  p.poll(S1, OTHER);
  return Object.assign(p, { S1, N1, OTHER });
}

test("Restart: the half-typed reply goes with the session to its new id, whether the answer or a list is here first", async () => {
  for (const listFirst of [false, true]) {
    const p = restartPage([["s1", "half a rep"], ["other", "another"]]);
    const done = p.ctx.restartSessionRun(p.S1);
    await tick();
    if (listFirst) assert.deepStrictEqual(p.poll(p.N1, p.OTHER), [["other", "another"], ["n1", "half a rep"]]);
    p.answer();
    await done;
    assert.deepStrictEqual(p.drafts(), [["other", "another"], ["n1", "half a rep"]]);
  }
});

test("Restart: what is typed in the reply box while the server is still at it goes along", async () => {
  const p = restartPage([["s1", "half a rep"]]);
  const done = p.ctx.restartSessionRun(p.S1, "use-saved-token");
  await tick();
  p.ctx.replyDrafts.set("s1", "half a reply, and more");
  p.answer();
  await done;
  assert.deepStrictEqual(p.drafts(), [["n1", "half a reply, and more"]]);
});

test("Restart: the page's own list names the new session at once, in the old one's place, so nothing takes it for a gone one", async () => {
  const p = restartPage([["s1", "half a rep"]]);
  p.poll(p.S1, { id: "sh", parent_id: "s1", parent_seat: "s1@1000", seat: "sh@1000", created: "2026-12-30T08:01:00Z" }, p.OTHER);
  const done = p.ctx.restartSessionRun(p.S1);
  await tick();
  p.answer();
  await done;
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.ctx.lastSessions.map((s) => [s.id, s.parent_id || ""]))), [["n1", ""], ["sh", "n1"], ["other", ""]]);
  assert.strictEqual(p.ctx.seatListOld([p.S1, p.OTHER]), true, "a list that was asked for before the restart is asked for again (sessions-poll.test.js)");
  assert.deepStrictEqual(p.poll(p.OTHER, p.N1), [["n1", "half a rep"]]);
  assert.deepStrictEqual(p.poll(p.OTHER), [], "it was in the list, and is not any more");
});

test("Interrupt and Bring work home: the same bound and the same sentence", async () => {
  const a = page();
  const i = a.ctx.interruptSession("s1");
  await tick();
  assert.strictEqual(a.hang.calls[0].url, "/api/sessions/s1/interrupt");
  await a.clk.advance(ACTION_TIMEOUT_MS);
  await i;
  assert.deepStrictEqual(a.out.toasts, [["Could not interrupt docs.", { error: true, detail: "The server did not answer within 60 s." }]]);
  const b = page();
  const h = b.ctx.bringHomeNow({ id: "s1" });
  await tick();
  assert.strictEqual(b.hang.calls[0].url, "/api/sessions/s1/bring-home");
  await b.clk.advance(ACTION_TIMEOUT_MS);
  await h;
  assert.deepStrictEqual(b.out.toasts, [["Could not bring work home from docs.", { error: true, detail: "The server did not answer within 60 s." }]]);
});

// Mac run 2026-11-30 (R2, UXB3): the menu item overwrote a box/feat-x the host had moved on, without a word. A not-ff
// branch it knows about is now named first, and only the answer Overwrite sends it; nothing else is ever sent.
test("Bring work home: a not-ff branch is named first; only Overwrite sends it, Keep brings the rest, Cancel sends nothing", async () => {
  const sess = { id: "s1", agent: "p", clone_of: "/r", return: { trigger: "idle", at: "t", not_home: [{ branch: "feat-x", reason: "not-ff" }, { branch: "w", reason: "checked-out" }] } };
  const accepted = () => {
    const calls = [];
    return { calls, fetch: async (url, opts) => { calls.push({ url, opts }); return { ok: true, status: 202, json: async () => ({ started: true }) }; } };
  };
  for (const [answer, wantBody] of [["confirm", '{"overwrite":["feat-x"]}'], ["alt", undefined]]) {
    const f = accepted();
    const { ctx, out } = page({ fetch: f.fetch });
    out.answer = answer;
    await ctx.bringHomeNow(sess);
    assert.strictEqual(out.asked.length, 1, answer + ": asked once");
    assert.strictEqual(out.asked[0].title, "Overwrite box/feat-x?");
    assert.strictEqual(f.calls.length, 1, answer + ": one request");
    assert.strictEqual(f.calls[0].url, "/api/sessions/s1/bring-home");
    assert.strictEqual(f.calls[0].opts.method, "POST");
    assert.strictEqual(f.calls[0].opts.body, wantBody, answer);
    if (wantBody) assert.strictEqual(f.calls[0].opts.headers["Content-Type"], "application/json");
    assert.deepStrictEqual(out.toasts, [["Bringing work home…", {}]]);
  }
  const f = accepted();
  const c = page({ fetch: f.fetch });
  c.out.answer = "cancel";
  await c.ctx.bringHomeNow(sess);
  assert.strictEqual(f.calls.length, 0, "Cancel: nothing is sent");
  assert.deepStrictEqual(c.out.toasts, []);
  // The profile's state knows it too (the profile page's press writes only that).
  const p = page({ fetch: accepted().fetch, profiles: [{ name: "p", not_home: { branches: [{ branch: "fix-y", reason: "not-ff" }] } }] });
  await p.ctx.bringHomeNow({ id: "s1", agent: "p", clone_of: "/r" });
  assert.strictEqual(p.out.asked[0].title, "Overwrite box/fix-y?");
  // Nothing known to be not-ff: no question, and no body (the server then only fast-forwards).
  const n = accepted();
  const q = page({ fetch: n.fetch });
  await q.ctx.bringHomeNow({ id: "s1", agent: "p", clone_of: "/r", return: { trigger: "idle", at: "t", not_home: [{ branch: "w", reason: "checked-out" }] } });
  assert.strictEqual(q.out.asked, undefined);
  assert.strictEqual(n.calls.length, 1);
  assert.strictEqual(n.calls[0].opts.body, undefined);
});

test("postSessionAction: a failure that is not a timeout keeps its old shape (status 0, no timeout flag)", async () => {
  const { ctx } = page({ fetch: () => Promise.reject(new TypeError("Failed to fetch")) });
  const res = await ctx.postSessionAction("s1", "interrupt");
  assert.deepStrictEqual([res.ok, res.status, res.timedOut], [false, 0, undefined]);
});

test("api: without timeoutMs nothing changes (no signal, no timer); with it the request carries one", async () => {
  const a = page({ fetch: async (url, opts) => ({ ok: true, status: 200, json: async () => ({ url, signal: !!(opts && opts.signal) }) }) });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(await a.ctx.api("/x"))), { url: "/x", signal: false });
  assert.strictEqual(a.clk.open, 0);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(await a.ctx.api("/x", { timeoutMs: 5 }))), { url: "/x", signal: true });
  assert.strictEqual(a.clk.open, 0, "the timer ends with the request");
});

test("the actions are wired to their bounds", () => {
  assert.match(fnSrc("killSession"), /method: "DELETE", timeoutMs: ACTION_TIMEOUT_MS/);
  assert.match(fnSrc("restartSessionRun"), /action = "restart"[\s\S]*postSessionAction\(s\.id, action, ACTION_SLOW_TIMEOUT_MS\)/);
  assert.match(fnSrc("spawnShellRun"), /"\/shell", \{ method: "POST", timeoutMs: ACTION_SLOW_TIMEOUT_MS \}/);
  assert.match(fnSrc("postSessionAction"), /ms = ACTION_TIMEOUT_MS/);
  const html = read("index.html");
  assert.ok(html.indexOf('<script src="/deadline.js"></script>') > 0 && html.indexOf('<script src="/deadline.js"></script>') < html.indexOf('<script src="/app.js"></script>'));
});

// #424: a Restart refused with not_shared keeps the server's sentence; on a Mac the toast also offers Share this folder… (desktop only: showToast
// ignores a link on the phone) with the refused path from the body.
function restartRefusal(body, over) {
  const toasts = [];
  const opened = [];
  const r = page(Object.assign({
    vmFoldersOn: true, spawnRefusedNeedsCopy: () => false, spawnRefusedBoxUnavailable: () => false,
    spawnRefusedNotShared: (s, c) => s === 400 && c === "not_shared", spawnShareMode: (b) => (b && b.need_write === false ? "ro" : "rw"),
    showToast: (msg, opts) => toasts.push([msg, opts]), openSafetyHome: async (...a) => { opened.push(JSON.parse(JSON.stringify(a))); return true; },
  }, over));
  return { ...r, toasts, opened, run: async () => {
    const done = r.ctx.restartSessionRun({ id: "s1", name: "docs" });
    await tick();
    r.hang.calls[0].answer({ ok: false, status: (over && over.status) || 400, statusText: "x", headers: { get: () => "" }, json: async () => body });
    await done;
  } };
}

test("Restart: a session that opens by itself later is no failure, and the toast says when", async () => {
  const at = new Date(2036, 11, 30, 14, 32, 0);
  const t = restartRefusal({ error: "workspace held: closed. This session opens by itself then.", code: "workspace_held", reopen_at: at.toISOString() }, { status: 409, dkRestartNamed: () => false, opensAtWords: require("../static/activity.js").opensAtWords });
  await t.run();
  assert.deepStrictEqual(t.toasts, [["docs opens at 14:32 by itself. Until then its folder is closed: AWS write credentials given out earlier may still be valid.", undefined]]);
});

test("Restart: a not_shared refusal keeps the server's sentence and links to the VM folders home with the refused path", async () => {
  const t = restartRefusal({ error: "~/work/<x> is not shared with the box VM", code: "not_shared", path: "~/work/<x>", pending: false, read_only: false, need_write: true });
  await t.run();
  assert.strictEqual(t.toasts.length, 1);
  assert.strictEqual(t.toasts[0][0], "Restart failed: ~/work/<x> is not shared with the box VM");
  assert.strictEqual(t.toasts[0][1].error, true);
  assert.strictEqual(t.toasts[0][1].link.label, "Share this folder…");
  t.toasts[0][1].link.run();
  assert.deepStrictEqual(t.opened, [["vmfolder", { path: "~/work/<x>", mode: "rw" }]]);
});

test("Restart: a conversation that is open or starting elsewhere is said in the server's words", async () => {
  for (const [code, error] of [["conversation_open", "This conversation is open in another window or terminal."], ["conversation_busy", "This conversation is being started already. Wait a moment, then try again."]]) {
    const t = restartRefusal({ error, code }, { status: 409, spawnRefusedNotShared: () => false, dkRestartNamed: () => false });
    await t.run();
    assert.deepStrictEqual(t.toasts.map((x) => x[0]), ["Restart failed: " + error]);
    assert.strictEqual(t.toasts[0][1].link, undefined);
    assert.deepStrictEqual(t.out.closed, [], "the ended session's tab stays");
  }
});

test("Restart: a conversation that is open in another session of this CuliBox has a link to that session", async () => {
  const went = [];
  const error = "This conversation is open in another CuliBox session. End it there, then try again.";
  const t = restartRefusal({ error, code: "conversation_open", session_id: "s2" },
    { status: 409, spawnRefusedNotShared: () => false, dkRestartNamed: () => false, psGoTo: (id, r) => went.push([id, r.title]) });
  await t.run();
  assert.strictEqual(t.toasts[0][0], "Restart failed: " + error);
  assert.strictEqual(t.toasts[0][1].link.label, "Open", "the word Past sessions uses");
  t.toasts[0][1].link.run();
  assert.deepStrictEqual(went, [["s2", "docs"]]);
});

test("Restart: an agent that may still run is said in the server's words, with a link when it is another session's", async () => {
  const error = "The last session of this conversation has ended. End that session, then resume it from Past sessions.";
  for (const [sid, label] of [["s2", "Show that session"], ["s1", undefined], ["", undefined]]) {
    const went = [];
    const t = restartRefusal({ error, code: "agent_left", session_id: sid || undefined },
      { status: 409, spawnRefusedNotShared: () => false, dkRestartNamed: () => false, PS_LEFT_LINK: "Show that session", psGoTo: (id) => went.push(id) });
    await t.run();
    assert.strictEqual(t.toasts[0][0], "Restart failed: " + error);
    const link = t.toasts[0][1].link;
    assert.strictEqual(link && link.label, label, sid);
    if (link) { link.run(); assert.deepStrictEqual(went, ["s2"]); }
  }
});

// #424 host review: a refused folder that is already listed (shared read-only, or added and not applied) opens the VM folders list, never
// an add card: the card would preselect a mode for a listed folder, and Add would switch that share with no note.
test("Restart: a read-only or pending folder's link opens the VM folders list, never an add card", async () => {
  for (const body of [
    { error: "~/proj is shared read-only with the box VM", code: "not_shared", path: "~/proj", pending: false, read_only: true, need_write: true },
    { error: "~/notes was added to the box VM folders but not applied yet", code: "not_shared", path: "~/notes", pending: true, read_only: false, need_write: false },
  ]) {
    const t = restartRefusal(body);
    await t.run();
    assert.strictEqual(t.toasts[0][0], "Restart failed: " + body.error, "the server's sentence");
    t.toasts[0][1].link.run();
    assert.deepStrictEqual(t.opened, [["vmfolder", { path: "" }]], body.path);
  }
});

test("Restart: a context-path refusal (need_write false) opens the card read only; off a Mac, or another refusal, no link", async () => {
  const ro = restartRefusal({ error: "e", code: "not_shared", path: "~/notes", need_write: false });
  await ro.run();
  ro.toasts[0][1].link.run();
  assert.deepStrictEqual(ro.opened, [["vmfolder", { path: "~/notes", mode: "ro" }]]);
  const off = restartRefusal({ error: "e", code: "not_shared", path: "~/notes" }, { vmFoldersOn: false });
  await off.run();
  assert.strictEqual(off.toasts[0][1].link, undefined);
  assert.strictEqual(off.toasts[0][1].error, true);
  const other = restartRefusal({ error: "nope", code: "unboxable_workspace" });
  await other.run();
  assert.strictEqual(other.toasts[0][1].link, undefined);
});

const BOXG = { metaLoaded: true, boxRuntime: "runc", boxUnavailableReason: "", boxDaemonReason: "", boxNextStep: "" }; // the page's box globals the refusal line reads
// #425: a Restart the box layer refused carries its next step: the desktop toast's one link; restart_serve has none and ends the sentence
// with the config banner's restart words.
test("Restart: a refusal's next step is the toast's one link (Try again, End N sessions…, How to turn it back on)", async () => {
  const r = restartRefusal({ error: "box b still runs 2 sessions; end them", code: "box_unavailable", next: { kind: "end_sessions", sessions: [{ id: "a", name: "one" }, { id: "b", name: "two" }] } },
    { ...BOXG, spawnRefusedBoxUnavailable: (s, c) => s === 400 && c === "box_unavailable", spawnBoxRefusalLine: (o) => o.message });
  await r.run();
  assert.strictEqual(r.toasts[0][0], "Restart failed: box b still runs 2 sessions; end them");
  assert.strictEqual(r.toasts[0][1].link.label, "End 2 sessions…");
  await r.toasts[0][1].link.run();
  assert.strictEqual(r.out.ran[0][0], "end_sessions");
  const retry = restartRefusal({ error: "the box changed", code: "box_unavailable", next: { kind: "retry" } },
    { ...BOXG, spawnRefusedBoxUnavailable: (s, c) => s === 400 && c === "box_unavailable", spawnBoxRefusalLine: (o) => o.message });
  await retry.run();
  assert.strictEqual(retry.toasts[0][1].link.label, "Try again");
  const doc = restartRefusal({ error: "seccomp is off", code: "box_unavailable", next: { kind: "seccomp_doc" } },
    { ...BOXG, spawnRefusedBoxUnavailable: (s, c) => s === 400 && c === "box_unavailable", spawnBoxRefusalLine: (o) => o.message });
  await doc.run();
  assert.strictEqual(doc.toasts[0][1].link.label, "How to turn it back on");
});

test("Restart: restart_serve has no link; its sentence ends with the restart words", async () => {
  const mk = (cmd) => restartRefusal({ error: "Egress control is not running.", code: "box_unavailable", next: { kind: "restart_serve" } },
    { ...BOXG, spawnRefusedBoxUnavailable: (s, c) => s === 400 && c === "box_unavailable", spawnBoxRefusalLine: (o) => o.message, spawnRestartCommand: async () => cmd });
  const a = mk("culibox service restart");
  await a.run();
  assert.strictEqual(a.toasts[0][0], "Restart failed: Egress control is not running. Restart: culibox service restart");
  assert.strictEqual(a.toasts[0][1].link, undefined);
  const b = mk("");
  await b.run();
  assert.strictEqual(b.toasts[0][0], "Restart failed: Egress control is not running. Stop the running culibox serve and start it again.");
});

test("Restart: Share this folder… wins over a next step, and a refusal with no next has no link", async () => {
  const both = restartRefusal({ error: "e", code: "not_shared", path: "~/n", next: { kind: "retry" } });
  await both.run();
  assert.strictEqual(both.toasts[0][1].link.label, "Share this folder…");
  const none = restartRefusal({ error: "nope", code: "box_unavailable" }, { ...BOXG, spawnRefusedBoxUnavailable: () => true, spawnBoxRefusalLine: (o) => o.message });
  await none.run();
  assert.strictEqual(none.toasts[0][1].link, undefined);
});
