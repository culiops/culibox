"use strict";
// stoppedbanner.js: the banner that offers Reopen all / End all for the sessions a restart stopped (reboot session
// restore, Task 7). The pure model and text, the DOM it paints, the Reopen-all run (POST, then a 2 s poll), and End all.
// The page's own globals (fetch, api, toasts, timers, killSession) are the test's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");
const { noticeDom, loadNotices, readRow, controlsOf, labelsOf, off } = require("./noticepage.js");
const shellnest = require("../static/shellnest.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const B = require("../static/stoppedbanner.js");

const row = (id, extra) => Object.assign({ id, name: id, status: "exited", exited: true }, extra);
const stopped = (id, extra) => row(id, Object.assign({ stopped: true, stopped_at: "2026-12-02T08:00:00Z" }, extra));

test("model: null without a stopped row; an ended row is not counted", () => {
  assert.strictEqual(B.stoppedBannerModel(null), null);
  assert.strictEqual(B.stoppedBannerModel(undefined), null);
  assert.strictEqual(B.stoppedBannerModel([]), null);
  assert.strictEqual(B.stoppedBannerModel([row("a"), { id: "b", status: "live" }]), null);
});

test("model: counts stopped rows (nested shells too), lists their ids, ended rows stay out", () => {
  const m = B.stoppedBannerModel([stopped("a"), row("b"), { id: "c", status: "live" }, stopped("d", { parent: "a" })]);
  assert.deepStrictEqual(m, { count: 2, reopening: false, ids: ["a", "d"] });
});

test("model: reopening is true when any stopped row is reopening", () => {
  const m = B.stoppedBannerModel([stopped("a"), stopped("b", { reopening: true })]);
  assert.strictEqual(m.reopening, true);
  assert.strictEqual(m.count, 2);
});

test("model: a session that opens by itself asks nothing of the person, so it is not counted", () => {
  const waits = (id) => stopped(id, { reopen_at: "2026-12-30T14:32:00Z", reopen_error: "closed" });
  assert.deepStrictEqual(B.stoppedBannerModel([stopped("a"), waits("b")]), { count: 1, reopening: false, ids: ["a"] });
  assert.strictEqual(B.stoppedBannerModel([waits("b"), waits("c")]), null);
  // Its shells come back with it; a shell of another one does not.
  const list = [waits("b"), stopped("b1", { parent_id: "b" }), stopped("a"), stopped("a1", { parent_id: "a" }), stopped("x1", { parent_id: "gone" })];
  assert.deepStrictEqual(B.stoppedBannerModel(list).ids, ["a", "a1", "x1"]);
  // While it opens too: no "Reopening…" with both buttons locked for what nobody started.
  assert.deepStrictEqual(B.stoppedBannerModel([stopped("a"), { ...waits("b"), reopening: true }]), { count: 1, reopening: false, ids: ["a"] });
  // Then the session is there and its shells still come back.
  const live = { id: "n", status: "live" }, back = stopped("n1", { parent_id: "n", reopening: true });
  assert.strictEqual(B.stoppedBannerModel([live, back]), null);
  assert.deepStrictEqual(B.stoppedBannerModel([live, back, stopped("a", { reopening: true })]), { count: 1, reopening: true, ids: ["a"] });
  assert.deepStrictEqual(B.stoppedBannerModel([live, stopped("n1", { parent_id: "n" })]).ids, ["n1"], "one that did not come back");
});

test("text: singular and plural title, body, labels", () => {
  const one = B.stoppedBannerText({ count: 1, reopening: false, ids: ["a"] });
  assert.strictEqual(one.title, "1 session stopped while CuliBox was off");
  assert.strictEqual(one.body, "The machine restarted or you logged out. Reopen continues each Claude conversation; other sessions start fresh in the same folder.");
  assert.strictEqual(one.reopenLabel, "Reopen all");
  assert.strictEqual(one.reopenDisabled, false);
  const many = B.stoppedBannerText({ count: 3, reopening: false, ids: ["a", "b", "c"] });
  assert.strictEqual(many.title, "3 sessions stopped while CuliBox was off");
});

test("text: Reopening… and disabled while a run is going (rows say so, or this page's own run)", () => {
  const rows = B.stoppedBannerText({ count: 2, reopening: true, ids: ["a", "b"] });
  assert.strictEqual(rows.reopenLabel, "Reopening…");
  assert.strictEqual(rows.reopenDisabled, true);
  assert.strictEqual(rows.endDisabled, true);
  const own = B.stoppedBannerText({ count: 2, reopening: false, ids: ["a", "b"] }, true);
  assert.strictEqual(own.reopenLabel, "Reopening…");
  assert.strictEqual(own.reopenDisabled, true);
});

test("summary toast: N reopened, or with the failures; nothing when the run had no rows", () => {
  assert.strictEqual(B.stoppedReopenSummary({ running: false, total: 3, reopened: 3, failed: 0 }), "3 reopened");
  assert.strictEqual(B.stoppedReopenSummary({ running: false, total: 3, reopened: 2, failed: 1 }), "2 reopened, 1 failed — see the stopped rows");
  assert.strictEqual(B.stoppedReopenSummary({ running: false, total: 3, reopened: 2, failed: 0, waiting: 1 }), "2 reopened, 1 opens later by itself — see the stopped rows");
  assert.strictEqual(B.stoppedReopenSummary({ running: false, total: 4, reopened: 1, failed: 1, waiting: 2 }), "1 reopened, 2 open later by themselves, 1 failed — see the stopped rows");
  assert.strictEqual(B.stoppedReopenSummary({ running: false, total: 0, reopened: 0, failed: 0 }), "");
  assert.strictEqual(B.stoppedReopenSummary(null), "");
});

test("End all confirm: the exact copy, plural and singular; not-home lines come from the shared note", () => {
  const o = B.stoppedEndAllOpts(3, []);
  assert.strictEqual(o.title, "End 3 stopped sessions?");
  assert.strictEqual(o.body, "Their conversations stay on disk and /resume can still open them.", "the question is in the title only");
  assert.strictEqual(o.confirmLabel, "End all");
  assert.strictEqual(o.danger, true);
  assert.deepStrictEqual(o.notes, []);
  const one = B.stoppedEndAllOpts(1, []);
  assert.strictEqual(one.title, "End 1 stopped session?");
  assert.strictEqual(one.body, "Its conversation stays on disk and /resume can still open it.");
});

test("End all confirm: a session on another named account says /resume needs the same account", () => {
  assert.strictEqual(B.stoppedEndAllOpts(1, [], false, true).body, "Its conversation stays on disk and /resume can still open it on the same account.");
  assert.strictEqual(B.stoppedEndAllOpts(2, [], false, true).body, "Their conversations stay on disk and /resume can still open them on the same account.");
});

test("End all: the account of the stopped rows decides the sentence", async () => {
  for (const [account, tail] of [["work", " on the same account."], ["claude-box", " on the same account."], ["default", "."], ["", "."], [undefined, "."]]) {
    const { box } = page({ sessions: [stopped("a"), stopped("b", { account }), row("c", { account: "other" })] });
    box.answer = false;
    await box.stoppedEndAll();
    assert.strictEqual(box.asked[0].body, "Their conversations stay on disk and /resume can still open them" + tail, String(account));
  }
});

test("End all confirm: a clone with work not home adds confirmKill's line, the same text", () => {
  const doc = {};
  doc.createElement = (t) => new EvNode(t, doc);
  global.document = doc;
  try { endAllNoteChecks(); } finally { delete global.document; }
});
function endAllNoteChecks() {
  const line = "1 branch not home";
  const single = B.stoppedEndAllOpts(2, [{ name: "api", line }]);
  assert.deepStrictEqual(single.notes, [[shellnest.notHomeNote(line)]]);
  assert.strictEqual(shellnest.notHomeNote(line), "Not home yet: 1 branch not home. It stays in the private copy until it comes home.");
  const two = B.stoppedEndAllOpts(3, [{ name: "api", line }, { name: "web", line: "2 files not committed" }]);
  assert.deepStrictEqual(two.notes.map((n) => n.join("")), [
    "api: " + shellnest.notHomeNote(line),
    "web: " + shellnest.notHomeNote("2 files not committed"),
  ]);
  // confirmKill's own dialog still carries the same sentence.
  const kd = shellnest.killDialogDeskOpts("api", "a", [], "", { notHome: line });
  assert.deepStrictEqual(kd.notes.map((n) => n.join("")), [shellnest.notHomeNote(line)]);
}

test("not-home items: only listed stopped clones with a line", () => {
  const sessions = [stopped("a", { clone_of: "/r", name: "api" }), stopped("b", { name: "plain" }), stopped("c", { clone_of: "/r", name: "web" }), row("d", { clone_of: "/r" })];
  const lineOf = (s) => (s.id === "a" ? "1 branch not home" : s.id === "d" ? "9 files" : "");
  assert.deepStrictEqual(B.stoppedNotHomeItems(sessions, ["a", "b", "c"], lineOf), [{ name: "api", line: "1 branch not home", profile: undefined }]);
});

// ---- the page ----------------------------------------------------------------------------------------------------------

function page(opts) {
  const o = opts || {};
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new EvNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const slot = doc.createElement("div"); slot.hidden = true;
  const list = noticeDom(doc);
  const timers = new Map();
  let nextTimer = 1;
  const box = {
    document: doc, window: { innerWidth: o.width || 1280 }, console, Date, Math, JSON, Promise, Array, Map, Set,
    lastSessions: o.sessions || [stopped("a"), stopped("b")],
    posts: [], gets: [], toasts: [], refreshes: 0, stores: 0, killed: [], asked: [], batches: [],
    postReply: { status: 202, body: { queued: 2 } },
    getReplies: [],
    answer: true,
    fetch: (url, init) => {
      box.posts.push({ url, init });
      const r = box.postReply;
      return Promise.resolve({ ok: r.status >= 200 && r.status < 300, status: r.status, json: async () => r.body });
    },
    withDeadline: (ms, run) => run({}),
    api: (p) => {
      box.gets.push(p);
      const r = box.getReplies.length > 1 ? box.getReplies.shift() : box.getReplies[0];
      if (r instanceof Error) return Promise.reject(r);
      return Promise.resolve(r);
    },
    refreshSessions: () => { box.refreshes++; return Promise.resolve(box.lastSessions); },
    refreshStore: () => { box.stores++; return Promise.resolve(); },
    showToast: (msg, op) => { box.toasts.push([msg, op || {}]); },
    pendingToast: (t) => { box.pending = t; return (r) => { box.pendingDone = r === undefined ? "none" : r; }; },
    askConfirm: (op) => { box.asked.push(op); return Promise.resolve(box.answer); },
    sessionNotHomeLine: (s) => s.notHome || "",
    notHomeAskLink: (label, profile) => ({ label, profile }),
    notHomeNote: shellnest.notHomeNote, acctCanonical: require("../static/accounts.js").acctCanonical,
    killSession: async (id, batch) => {
      box.killed.push(id); box.batches.push(batch);
      const gone = box.goneIds && box.goneIds.includes(id);
      const bad = box.badIds && box.badIds.includes(id);
      batch.collect(id)(gone ? { msg: "", opts: { gone: true } } : bad ? { msg: "End failed: boom", opts: { error: true } } : { msg: "Ended " + id, opts: { desktopOnly: true } });
    },
    setTimeout: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { timers.delete(id); },
    els: { "stopped-banner-slot": slot, "side-notices": list },
  };
  doc.getElementById = (id) => box.els[id] || null;
  const ctx = vm.createContext(box);
  loadNotices(ctx);
  new vm.Script(read("stoppedbanner.js"), { filename: "stoppedbanner.js" }).runInContext(ctx);
  // Fires the one pending timer (there must never be two).
  const fire = async () => {
    assert.ok(timers.size <= 1, "never two polling timers, got " + timers.size);
    const t = [...timers.values()][0];
    timers.clear();
    if (t) t.fn();
    await flush();
  };
  return { box, doc, slot, list, timers, fire };
}
const flush = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setImmediate(r)); };
const btns = (slot) => Array.from(slot.querySelectorAll("button"));
const click = (b) => b.dispatchEvent({ type: "click" });

test("vm, no require: every name app.js calls is a global of the classic script", () => {
  const { box } = page();
  for (const n of ["stoppedBannerModel", "stoppedBannerText", "paintStoppedBanner", "stoppedBannerSync", "stoppedBannerStart"]) {
    assert.strictEqual(typeof box[n], "function", n + " must be a global function declaration");
  }
});

test("start paints a row from the list: amber, how many, Reopen all, End all in its menu, why in the tooltip", () => {
  const { box, list, slot } = page();
  box.stoppedBannerStart();
  assert.strictEqual(list.hidden, false);
  assert.strictEqual(slot.children.length, 0, "nothing in the phone's slot on the desktop");
  const r = readRow(list, "stopped");
  assert.strictEqual(r.tone, "amber");
  assert.strictEqual(r.role, "status");
  assert.strictEqual(r.text, "2 sessions stopped");
  assert.strictEqual(r.tip, "2 sessions stopped while CuliBox was off. The machine restarted or you logged out. Reopen continues each Claude conversation; other sessions start fresh in the same folder.");
  assert.strictEqual(r.action.textContent, "Reopen all");
  assert.deepStrictEqual(labelsOf(list), ["Reopen all", "End all"]);
});

test("design §2.3: the banner shows on the phone too, no mobileActive gate on whether it shows", () => {
  const { box, slot } = page({ width: 390 });
  box.mobileActive = () => true;
  box.stoppedBannerStart();
  assert.strictEqual(slot.hidden, false);
  assert.strictEqual(btns(slot).length, 3, "the title button, Reopen all, End all");
});

// The phone's one-row build (design §2.3): the page's mobileActive decides, as diskbanner.js does.
function phonePage(opts) {
  const p = page(Object.assign({ width: 390 }, opts));
  p.box.phone = true;
  p.box.mobileActive = () => p.box.phone;
  return p;
}

test("design §2.3: a phone stopped banner is one row: a title button (aria-expanded=false) and Reopen all; the paragraph and End all are in .banner-more", () => {
  const { box, slot } = phonePage();
  box.stoppedBannerStart();
  const b = slot.children[0];
  assert.strictEqual(b.className, "banner is-needs");
  assert.strictEqual(b.getAttribute("role"), "status");
  const tog = b.querySelector(".banner-tog");
  assert.strictEqual(tog.tag, "button");
  assert.strictEqual(tog.type, "button");
  assert.strictEqual(tog.className, "banner-title banner-tog");
  assert.strictEqual(tog.textContent, "2 sessions stopped while CuliBox was off");
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const more = b.querySelector(".banner-more");
  assert.ok(more.getAttribute("id"));
  assert.strictEqual(tog.getAttribute("aria-controls"), more.getAttribute("id"));
  assert.strictEqual(more.querySelector("p").textContent, "The machine restarted or you logged out. Reopen continues each Claude conversation; other sessions start fresh in the same folder.");
  assert.deepStrictEqual(Array.from(more.querySelectorAll("button")).map((x) => x.textContent), ["End all"]);
  const row = b.querySelector(".banner-row");
  assert.deepStrictEqual(row.children.map((x) => x.textContent), ["2 sessions stopped while CuliBox was off", "Reopen all"]);
});

test("a tap on the title opens and closes the rest and does not press Reopen all; Reopen all and End all still work", async () => {
  const { box, slot } = phonePage();
  box.stoppedBannerStart();
  const b = slot.children[0];
  const tog = b.querySelector(".banner-tog");
  click(tog);
  assert.strictEqual(slot.children[0], b, "a toggle does not rebuild the banner");
  assert.ok(b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "true");
  assert.strictEqual(box.posts.length, 0, "the title is not the main button");
  click(tog);
  assert.ok(!b.classList.contains("open"));
  assert.strictEqual(tog.getAttribute("aria-expanded"), "false");
  const [, reopen] = b.querySelector(".banner-row").children;
  click(reopen);
  await flush();
  assert.strictEqual(box.posts.length, 1, "Reopen all posts");
  click(b.querySelector(".banner-more").querySelector("button"));
  await flush();
  assert.strictEqual(box.asked.length, 1, "End all asks");
});

test("a phone banner keeps the busy labels and disabled state of stoppedBannerText", () => {
  const { box, slot } = phonePage({ sessions: [stopped("a", { reopening: true }), stopped("b")] });
  box.stoppedBannerStart();
  const reopen = slot.querySelector(".banner-row").children[1];
  const end = slot.querySelector(".banner-more").querySelector("button");
  assert.strictEqual(reopen.textContent, "Reopening…");
  assert.strictEqual(reopen.disabled, true);
  assert.strictEqual(end.disabled, true);
  assert.strictEqual(slot.querySelector(".banner-tog").disabled, false, "the title stays tappable while a run goes");
});

test("crossing the edge with the banner open: a row on the desktop, and still open back on the phone", () => {
  const { box, slot, list } = phonePage();
  box.stoppedBannerStart();
  click(slot.querySelector(".banner-tog"));
  box.phone = false;
  box.stoppedBannerSync();
  assert.strictEqual(slot.children.length, 0, "no banner in the slot on the desktop");
  assert.deepStrictEqual(labelsOf(list), ["Reopen all", "End all"]);
  box.phone = true;
  box.stoppedBannerSync();
  assert.ok(slot.children[0].classList.contains("open"), "back on the phone it is still open");
  assert.strictEqual(readRow(list, "stopped"), null, "no row on the phone");
});

test("open survives a repaint with a new count, and a banner that comes back starts closed", () => {
  const { box, slot } = phonePage();
  box.stoppedBannerStart();
  click(slot.querySelector(".banner-tog"));
  box.lastSessions = [stopped("a"), stopped("b"), stopped("c")];
  box.stoppedBannerSync();
  const b = slot.children[0];
  assert.strictEqual(b.querySelector(".banner-tog").textContent, "3 sessions stopped while CuliBox was off");
  assert.ok(b.classList.contains("open"), "still open");
  assert.strictEqual(b.querySelector(".banner-tog").getAttribute("aria-expanded"), "true");
  box.lastSessions = [];
  box.stoppedBannerSync();
  assert.strictEqual(slot.hidden, true);
  box.lastSessions = [stopped("a")];
  box.stoppedBannerSync();
  const again = slot.children[0];
  assert.ok(!again.classList.contains("open"), "a banner that comes back starts closed");
  assert.strictEqual(again.querySelector(".banner-tog").getAttribute("aria-expanded"), "false");
});

test("crossing the phone breakpoint repaints at once, from the last list (a matchMedia listener from start)", () => {
  const { box, slot, list } = phonePage();
  let listener = null;
  box.mobileMediaQuery = () => "(max-width: 700px)";
  box.window.matchMedia = (q) => ({ q, addEventListener: (t, fn) => { assert.strictEqual(t, "change"); listener = fn; } });
  box.stoppedBannerStart();
  assert.ok(listener, "start registers the listener");
  box.phone = false;
  listener();
  assert.strictEqual(slot.children.length, 0);
  assert.ok(readRow(list, "stopped"));
});

test("stoppedBannerSync repaints when the layout crosses the edge", () => {
  const { box, slot, list } = phonePage();
  box.stoppedBannerStart();
  assert.ok(slot.children[0].querySelector(".banner-tog"));
  box.phone = false;
  box.stoppedBannerSync();
  assert.strictEqual(slot.children.length, 0);
  const desk = list.querySelector(".nrow");
  box.stoppedBannerSync();
  assert.strictEqual(list.querySelector(".nrow"), desk, "an unchanged row is not rebuilt");
  box.phone = true;
  box.stoppedBannerSync();
  assert.ok(slot.children[0].querySelector(".banner-tog"));
  assert.strictEqual(readRow(list, "stopped"), null);
});

test("no stopped row: the slot is empty and hidden; sync follows the list", () => {
  const { box, list: slot } = page({ sessions: [row("a")] });
  box.stoppedBannerStart();
  assert.strictEqual(slot.hidden, true);
  assert.strictEqual(slot.children.length, 0);
  box.lastSessions = [stopped("a")];
  box.stoppedBannerSync();
  assert.strictEqual(slot.hidden, false);
  box.lastSessions = [];
  box.stoppedBannerSync();
  assert.strictEqual(slot.hidden, true);
});

test("an unchanged state is not repainted (a screen reader hears it once)", () => {
  const { box, list: slot } = page();
  box.stoppedBannerStart();
  const first = slot.querySelector(".nrow");
  box.stoppedBannerSync();
  assert.strictEqual(slot.querySelector(".nrow"), first);
});

test("rows reopening: the first button reads Reopening… and both are disabled", () => {
  const { box, list: slot } = page({ sessions: [stopped("a", { reopening: true }), stopped("b")] });
  box.stoppedBannerStart();
  const [re, end] = controlsOf(slot);
  assert.strictEqual(re.textContent, "Reopening…");
  assert.strictEqual(re.disabled, true);
  assert.strictEqual(off(end), true);
});

test("text: End all in progress disables both buttons but the label stays Reopen all", () => {
  const t = B.stoppedBannerText({ count: 2, reopening: false, ids: ["a", "b"] }, false, true);
  assert.strictEqual(t.reopenDisabled, true);
  assert.strictEqual(t.endDisabled, true);
  assert.strictEqual(t.reopenLabel, "Reopen all");
});

test("End all in progress: the banner repaints with both buttons disabled, and arms them again at the end", async () => {
  const { box, list: slot } = page();
  let release;
  box.askConfirm = (op) => { box.asked.push(op); return new Promise((r) => { release = r; }); };
  box.stoppedBannerStart();
  assert.deepStrictEqual(controlsOf(slot).map(off), [false, false]);
  click(controlsOf(slot)[1]);
  await flush();
  assert.deepStrictEqual(controlsOf(slot).map(off), [true, true], "both off while End all runs");
  assert.strictEqual(controlsOf(slot)[0].textContent, "Reopen all", "nothing is reopening");
  // A click on Reopen all that still gets through (the key changed, so the DOM was repainted) is not the point:
  // the button is disabled. Finish the run.
  release(false);
  await flush();
  assert.deepStrictEqual(controlsOf(slot).map(off), [false, false], "armed again once the loop ends");
});

test("Reopen all: POST like the restart POST, then ONE 2 s poll; the summary toast when it ends", async () => {
  const { box, list: slot, timers, fire } = page();
  box.getReplies = [{ running: true, total: 2, reopened: 1, failed: 0 }, { running: false, total: 2, reopened: 1, failed: 1 }];
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(box.posts.length, 1);
  assert.strictEqual(box.posts[0].url, "/api/sessions/reopen-stopped");
  assert.strictEqual(box.posts[0].init.method, "POST");
  assert.strictEqual(box.posts[0].init.headers, undefined, "sent the way the restart POST is: method only");
  assert.strictEqual(controlsOf(slot)[0].textContent, "Reopening…", "disabled at once, before any poll");
  assert.strictEqual(controlsOf(slot)[0].disabled, true);
  // Pressing it again while it runs does nothing.
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(box.posts.length, 1);
  // The poll ticks every 2 s.
  assert.strictEqual(timers.size, 1);
  assert.strictEqual([...timers.values()][0].ms, 2000);
  await fire();
  assert.deepStrictEqual(box.gets, ["/api/sessions/reopen-stopped"]);
  assert.strictEqual(box.refreshes >= 1, true);
  assert.strictEqual(box.toasts.length, 0, "still running: no toast");
  assert.strictEqual(timers.size, 1);
  await fire();
  assert.strictEqual(box.gets.length, 2);
  assert.strictEqual(timers.size, 0, "the run ended: the timer is cleared");
  assert.deepStrictEqual(box.toasts.map((t) => t[0]), ["1 reopened, 1 failed — see the stopped rows"]);
});

test("Reopen all: the sessions that were stopped at the press were asked for on this page, until the list after the end", async () => {
  const { box, list: slot, fire } = page();
  box.lastSessions = [stopped("a", { seat: "a@1" }), stopped("w", { seat: "w@1", reopen_at: "2026-12-30T14:32:00Z" }), stopped("n"), { id: "b", status: "live", seat: "b@1" }];
  box.getReplies = [{ running: true, total: 2, reopened: 1, failed: 0 }, { running: false, total: 2, reopened: 2, failed: 0 }];
  box.stoppedBannerStart();
  const asked = () => ["a@1", "w@1", "b@1", undefined].map((seat) => box.stoppedAskedHere({ id: "x", seat }));
  const seen = [], refresh = box.refreshSessions, post = box.fetch;
  box.refreshSessions = (...a) => { seen.push(asked()); return refresh(...a); };
  box.fetch = (...a) => { seen.push(asked()); return post(...a); };
  const none = [false, false, false, false], a = [true, false, false, false];
  assert.deepStrictEqual(asked(), none);
  click(controlsOf(slot)[0]);
  await flush();
  box.lastSessions = [{ id: "a2", status: "live", seat: "a@1" }];
  await fire();
  await fire();
  assert.deepStrictEqual(seen, [a, a, a, a], "the POST, the list after it, and the list of each poll");
  assert.deepStrictEqual(asked(), none);
});

test("Reopen all that was refused asked for nothing", async () => {
  const { box, list: slot } = page();
  box.lastSessions = [stopped("a", { seat: "a@1" })];
  box.fetch = () => Promise.resolve({ ok: false, status: 500, json: async () => ({}) });
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(box.stoppedAskedHere({ id: "a2", seat: "a@1" }), false);
});

test("Reopen all: the list is refreshed right after the 202, so the rows show reopening… in a short run", async () => {
  const { box, list: slot } = page();
  box.getReplies = [{ running: true, total: 2, reopened: 0, failed: 0 }];
  box.stoppedBannerStart();
  const before = box.refreshes;
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(box.refreshes - before, 1, "one refresh at once, before any 2 s poll");
  assert.strictEqual(box.gets.length, 0, "and no status GET yet");
});

test("Reopen all: when the run ends clean the toast is N reopened and the button is armed again", async () => {
  const { box, list: slot, fire } = page();
  box.getReplies = [{ running: false, total: 2, reopened: 2, failed: 0 }];
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  await fire();
  assert.deepStrictEqual(box.toasts.map((t) => t[0]), ["2 reopened"]);
  assert.strictEqual(controlsOf(slot)[0].textContent, "Reopen all");
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
});

test("Reopen all: queued 0 is nothing to reopen: no poll, no toast, button armed again", async () => {
  const { box, list: slot, timers } = page();
  box.postReply = { status: 202, body: { queued: 0 } };
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(timers.size, 0);
  assert.strictEqual(box.gets.length, 0);
  assert.strictEqual(box.toasts.length, 0);
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
});

test("Reopen all: 409 reopen_running (another tab) is already running: poll, no error toast", async () => {
  const { box, list: slot, timers, fire } = page();
  box.postReply = { status: 409, body: { error: "a reopen is running", code: "reopen_running" } };
  box.getReplies = [{ running: false, total: 2, reopened: 2, failed: 0 }];
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(timers.size, 1);
  assert.strictEqual(box.toasts.length, 0);
  assert.strictEqual(box.refreshes, 1, "the running run's rows show at once");
  await fire();
  assert.deepStrictEqual(box.toasts.map((t) => [t[0], !!t[1].error]), [["2 reopened", false]]);
});

test("Reopen all: 423 store_locked says the server's message, offers the Unlock route, polls nothing", async () => {
  const { box, list: slot, timers } = page();
  box.postReply = { status: 423, body: { error: "The secret store is locked. Unlock it first.", code: "store_locked" } };
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(timers.size, 0);
  assert.strictEqual(box.stores, 1, "refreshStore: the banner with the passphrase field");
  assert.deepStrictEqual(box.toasts.map((t) => [t[0], !!t[1].error]), [["Reopen failed: The secret store is locked. Unlock it first.", true]]);
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
});

test("Reopen all: another failure is one error toast and the button is armed again", async () => {
  const { box, list: slot, timers } = page();
  box.postReply = { status: 500, body: null };
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(timers.size, 0);
  assert.deepStrictEqual(box.toasts.map((t) => [t[0], !!t[1].error]), [["Reopen failed (500).", true]]);
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
});

test("the poll gives up quietly after repeated GET failures, with its timer cleared", async () => {
  const { box, list: slot, timers, fire } = page();
  box.getReplies = [new Error("offline")];
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  for (let i = 0; i < 20 && timers.size; i++) await fire();
  assert.strictEqual(timers.size, 0);
  assert.strictEqual(box.toasts.length, 0);
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
});

test("a status GET that never answers times out, counts as a failure, and after 5 the loop stops with the buttons armed", async () => {
  const { box, list: slot, timers, fire } = page();
  box.opts = [];
  // Like the page's api(): with timeoutMs the request is cut after that long (here by a fake timer); without it, it hangs forever.
  box.api = (p, o) => {
    box.gets.push(p); box.opts.push(o);
    return new Promise((_, rej) => { if (o && o.timeoutMs) box.setTimeout(() => rej(new Error("timed out")), o.timeoutMs); });
  };
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(controlsOf(slot)[0].disabled, true);
  await fire(); // the poll tick: the GET starts, its deadline timer is the one pending
  for (let i = 0; i < 12 && timers.size; i++) await fire();
  assert.strictEqual(timers.size, 0, "the loop stopped and no timer is left");
  assert.strictEqual(box.gets.length, 5, "five GETs, each timed out");
  assert.ok(box.opts.every((o) => o && o.timeoutMs > 0), "every status GET carries a deadline");
  assert.strictEqual(box.toasts.length, 0);
  assert.strictEqual(controlsOf(slot)[0].textContent, "Reopen all");
  assert.strictEqual(controlsOf(slot)[0].disabled, false);
  assert.strictEqual(controlsOf(slot)[1].disabled, false);
});

test("a second poll never starts while one is going", async () => {
  const { box, list: slot, timers } = page();
  box.postReply = { status: 409, body: { code: "reopen_running", error: "x" } };
  box.getReplies = [{ running: true, total: 2, reopened: 0, failed: 0 }];
  box.stoppedBannerStart();
  click(controlsOf(slot)[0]);
  await flush();
  click(controlsOf(slot)[0]);
  await flush();
  assert.strictEqual(box.posts.length, 1);
  assert.strictEqual(timers.size, 1);
});

test("End all: one confirm with the copy, then the kill action per stopped id; one summary toast", async () => {
  const { box, list: slot } = page({ sessions: [stopped("a"), stopped("b"), row("c"), stopped("d")] });
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  await flush();
  assert.strictEqual(box.asked.length, 1);
  assert.strictEqual(box.asked[0].title, "End 3 stopped sessions?");
  assert.strictEqual(box.asked[0].body, "Their conversations stay on disk and /resume can still open them.");
  assert.deepStrictEqual(box.killed, ["a", "b", "d"]);
  assert.ok(box.batches.every((b) => b.skipGone === true), "an id already gone is skipped quietly");
  assert.deepStrictEqual(box.pendingDone.msg, "Ended 3 stopped sessions");
  assert.strictEqual(box.refreshes >= 1, true);
});

test("End all: cancel kills nothing", async () => {
  const { box, list: slot } = page();
  box.answer = false;
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  await flush();
  assert.deepStrictEqual(box.killed, []);
});

test("End all: an id already gone adds no toast and is not counted; a real failure is an error toast", async () => {
  const { box, list: slot } = page({ sessions: [stopped("a"), stopped("b"), stopped("c")] });
  box.goneIds = ["a"];
  box.badIds = ["c"];
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  await flush();
  assert.strictEqual(box.pendingDone.msg, "Ended 1 stopped session");
  assert.deepStrictEqual(box.toasts.map((t) => [t[0], !!t[1].error]), [["End failed: boom", true]]);
});

test("End all: every id already gone says nothing", async () => {
  const { box, list: slot } = page({ sessions: [stopped("a")] });
  box.goneIds = ["a"];
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  await flush();
  assert.strictEqual(box.pendingDone, "none");
  assert.strictEqual(box.toasts.length, 0);
});

test("End all: a clone's not-home line rides in the confirm", async () => {
  const { box, list: slot } = page({ sessions: [stopped("a", { clone_of: "/r", notHome: "1 branch not home" }), stopped("b")] });
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  await flush();
  assert.deepStrictEqual(Array.from(box.asked[0].notes, (n) => n.join("")), [shellnest.notHomeNote("1 branch not home")]);
});

test("End all twice in a row asks once", async () => {
  const { box, list: slot } = page();
  let release;
  box.askConfirm = (op) => { box.asked.push(op); return new Promise((r) => { release = r; }); };
  box.stoppedBannerStart();
  click(controlsOf(slot)[1]);
  click(controlsOf(slot)[1]);
  await flush();
  assert.strictEqual(box.asked.length, 1);
  release(false);
  await flush();
});

// ---- killSession's quiet skip, from the page's own source -------------------------------------------------------------

test("killSession: a batch that asks to skip gone ids takes a 404 as done, not as a failure", async () => {
  const src = read("app.js");
  const start = src.indexOf("async function killSession(id, batch) {");
  assert.ok(start > 0);
  const end = src.indexOf("\n}\n", start) + 3;
  const killing = new Set();
  const log = { closed: [], refreshed: 0, deleted: [] };
  const mk = (status) => vm.runInNewContext(src.slice(start, end) + "\nkillSession;", {
    killing, endedMark: () => {}, endedByMe: new Map(), lastSessions: [{ id: "x", name: "x" }], Date, Promise,
    pendingToast: () => () => {}, toastFailText: () => ({ text: "", detail: "" }),
    refreshSessions: async () => { log.refreshed++; },
    api: async (p, o) => { log.deleted.push(p); const e = new Error("no such session"); e.status = status; throw e; },
    ACTION_TIMEOUT_MS: 1, closeTerminal: (id) => log.closed.push(id),
  });
  const results = [];
  await mk(404)("x", { skipGone: true, collect: () => (r) => results.push(r) });
  assert.strictEqual(results.length, 1);
  assert.notStrictEqual(results[0].opts.error, true);
  assert.strictEqual(results[0].opts.gone, true);
  assert.deepStrictEqual(log.closed, ["x"]);
  // Without the flag a 404 is still the failure it always was.
  const results2 = [];
  await mk(404)("x", { collect: () => (r) => results2.push(r) });
  assert.strictEqual(results2[0].opts.error, true);
  // And another status with the flag is a failure too.
  const results3 = [];
  await mk(500)("x", { skipGone: true, collect: () => (r) => results3.push(r) });
  assert.strictEqual(results3[0].opts.error, true);
});

// --- #424: End all names a link per clone with work not home ------------------------------------------------------
test("End all confirm (#424): one clone not home gets one link to Came home (a phone: Branches); several get one named link each", () => {
  const doc = {};
  doc.createElement = (t) => new EvNode(t, doc);
  global.document = doc;
  try {
    const one = B.stoppedEndAllOpts(2, [{ name: "api", line: "1 branch not home", profile: "p1" }]);
    assert.deepStrictEqual(one.tail.map((l) => l.textContent), ["Open Came home"]);
    assert.deepStrictEqual(B.stoppedEndAllOpts(2, [{ name: "api", line: "x", profile: "p1" }], true).tail.map((l) => l.textContent), ["Open Branches"], "a phone");
    const two = B.stoppedEndAllOpts(3, [{ name: "api", line: "1 branch not home", profile: "p1" }, { name: "we<b>b", line: "2 files not committed", profile: "p2" }]);
    assert.deepStrictEqual(two.tail.map((l) => l.textContent), ["Open Came home for api", "Open Came home for we<b>b"]);
    assert.deepStrictEqual(B.stoppedEndAllOpts(3, [{ name: "api", line: "x", profile: "p1" }, { name: "web", line: "y", profile: "p2" }], true).tail.map((l) => l.textContent), ["Open api Branches", "Open web Branches"], "a phone");
    assert.ok(two.tail.every((l) => l.children.length === 0), "a name is text, never an element");
    assert.ok(!("tail" in B.stoppedEndAllOpts(2, [])), "no clone not home: no link");
  } finally { delete global.document; }
});

test("End all confirm (#424): each link opens its own clone's project and closes the ask with cancel", async () => {
  const doc = {};
  doc.createElement = (t) => new EvNode(t, doc);
  const closed = [];
  doc.getElementById = (id) => (id === "ask-modal" ? { open: true, addEventListener(t, fn) { this.fn = fn; }, close(v) { closed.push(v); setImmediate(() => this.fn()); } } : null);
  global.document = doc;
  const opened = [];
  Object.assign(global, { openCameHome: async (p) => { opened.push(p); return true; } });
  try {
    const o = B.stoppedEndAllOpts(3, [{ name: "a", line: "x", profile: "p1" }, { name: "b", line: "y", profile: "p2" }]);
    o.tail[1].onclick({ stopPropagation() {} });
    await new Promise((r) => setImmediate(r));
    assert.deepStrictEqual(closed, ["cancel"]);
    assert.deepStrictEqual(opened, ["p2"]);
  } finally { for (const k of ["document", "openCameHome"]) delete global[k]; }
});

test("not-home items carry the clone's profile (#424)", () => {
  const sessions = [stopped("a", { clone_of: "/r", name: "api", agent: "p1" })];
  assert.deepStrictEqual(B.stoppedNotHomeItems(sessions, ["a"], () => "1 branch not home"), [{ name: "api", line: "1 branch not home", profile: "p1" }]);
});
