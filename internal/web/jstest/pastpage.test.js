"use strict";
// pastpage.js: the Past sessions page (desktop): what it draws, what it asks and when, what survives a repaint, and the one start behind
// Resume. The words themselves are pastmodel.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const { psPage, err, settle } = require("./pspage.js");

const NOW = new Date(2026, 5, 10, 12, 0).getTime();
const ago = (h) => new Date(NOW - h * 3600000).toISOString();
const R = (n, more) => Object.assign({ place: "box:p", id: "id-" + n, title: "T" + n, project: "culipulse", tier: "box", cwd: "/home/user/culipulse", last_activity: ago(1), state: "ready" }, more);
const many = (n) => Array.from({ length: n }, (_, i) => R(i + 1));
const LIST = (rows, more) => Object.assign({ rows, total: rows.length, projects: ["culipulse", "docs"], unmatched: 0, unreadable: false }, more);
const later = () => { let go, fail; const p = new Promise((a, b) => { go = a; fail = b; }); return Object.assign(p, { go, fail }); };
const same = (a, b, msg) => assert.ok(a === b, msg || "another node");
const params = (url) => Object.fromEntries(new URL("http://x" + url).searchParams);

// make({rows | list(params), item(params), post(body)})
function make(o) {
  return psPage(Object.assign({
    now: NOW,
    api: (url, body) => {
      if (body) return o.post(body, url);
      if (url.startsWith("/api/past-sessions/item?")) return o.item ? o.item(params(url)) : {};
      const p = params(url);
      if (o.list) return o.list(p);
      const rows = typeof o.rows === "function" ? o.rows() : o.rows || [];
      return LIST(rows.slice(+p.offset, +p.offset + +p.limit), Object.assign({ total: rows.length }, o.more));
    },
  }, o));
}

// --- the page --------------------------------------------------------------------------------------------------

test("the head, the groups, each state's button and reason, and the foot", async () => {
  const t = make({ rows: [
    R(1), R(2, { state: "open", session_id: "s2", last_activity: ago(2) }), R(3, { state: "form", reason: "AWS connection staging can now write", last_activity: ago(20) }),
    R(4, { state: "off", can_new: true, reason: "The private copy is gone", last_activity: ago(90) }), R(5, { state: "off", reason: "The project x is gone", last_activity: ago(900) }),
  ], more: { unmatched: 12 } });
  assert.strictEqual(await t.open(), true);
  assert.strictEqual(t.run("currentPage()"), "past-page");
  same(t.doc.activeElement, t.el("past-q"), "what is typed right after opening searches");
  assert.deepStrictEqual(t.text("ps-group"), ["Today", "Yesterday", "Last 7 days", "Older"]);
  const acts = ["T1", "T2", "T3", "T4", "T5"].map((x) => (t.act(x) ? t.act(x).textContent : null));
  assert.deepStrictEqual(acts, ["Resume", "Open", "Resume…", "New session here", null]);
  assert.deepStrictEqual(t.text("ps-why"), ["AWS connection staging can now write", "The private copy is gone", "The project x is gone"]);
  assert.strictEqual(t.text("ps-sub")[0], "culipulse · box · ~/culipulse · 1 h ago");
  assert.strictEqual(t.act("T1").getAttribute("aria-label"), "Resume: T1");
  assert.deepStrictEqual(t.text("ps-status"), ["Claude Code deletes old conversations by itself. Claude Code's docs", "12 older box conversations are not listed: CuliBox cannot tell their project."]);
  const a = t.body().querySelector("a");
  assert.deepStrictEqual([a.target, a.rel, a.href.startsWith("https://code.claude.com/docs/")], ["_blank", "noopener noreferrer", true]);
  assert.strictEqual(t.btn("Show more"), undefined);
  assert.strictEqual(t.el("side-past").getAttribute("aria-current"), "page");
});

test("strings from the server are text, never markup", async () => {
  const bad = '<img src=x onerror="1">';
  const t = make({
    rows: [R(1, { title: bad, project: bad, cwd: bad, reason: bad, state: "form" })], more: { projects: [bad] },
    item: () => ({ first_message: bad, model: bad, branch: bad, account: bad, permission: bad }),
  }); // PNode throws on innerHTML
  await t.open();
  t.fold(bad).click();
  await settle();
  assert.strictEqual(t.el("past-page").querySelectorAll("img").length, 0);
  assert.deepStrictEqual([t.text("ps-title")[0], t.text("ps-why")[0], t.text("ps-first")[0]], [bad, bad, bad]);
  assert.strictEqual(t.el("past-project").children[1].textContent, bad);
  assert.strictEqual(t.body().querySelectorAll("dd").length, 5);
});

test("never at 700 px or below: no page, no request, no sidebar row, no start", async () => {
  const t = make({ width: 700, rows: many(1), post: () => ({ id: "s" }) });
  t.box.psStart();
  assert.strictEqual(t.el("side-past").hidden, true);
  assert.strictEqual(await t.open(), false);
  assert.strictEqual(await t.box.pastResume(R(1)), null);
  await t.poll([{ id: "a" }]);
  assert.deepStrictEqual([t.run("currentPage()"), t.box.calls, t.box.posts], ["", [], []]);
});

test("the sidebar's row opens the page, and goes when the window becomes a phone's", async () => {
  const t = make({ rows: many(1) });
  t.box.psStart();
  assert.strictEqual(t.el("side-past").hidden, false);
  assert.deepStrictEqual(t.box.calls, [], "nothing is asked before it is opened");
  t.el("side-past").click();
  await settle();
  assert.strictEqual(t.run("currentPage()"), "past-page");
  t.box.innerWidth = 600;
  for (const fn of t.box.media) fn();
  assert.strictEqual(t.el("side-past").hidden, true);
});

test("Esc clears a search first, then closes the page", async () => {
  const t = make({ rows: many(1) });
  await t.open({ q: "kms" });
  assert.strictEqual(t.el("past-q").value, "kms");
  const esc = () => { const e = { type: "keydown", key: "Escape", bubbles: true }; t.el("past-q").dispatchEvent(e); for (const fn of t.doc.ev.keydown) fn(e); };
  esc();
  await settle();
  assert.deepStrictEqual([t.el("past-q").value, t.run("currentPage()"), params(t.box.calls.at(-1)).q], ["", "past-page", ""]);
  esc();
  assert.strictEqual(t.run("currentPage()"), "");
});

test("empty, no match, unreadable and failed each say their own thing", async () => {
  let ans = LIST([]);
  const t = make({ list: () => { if (ans instanceof Error) throw ans; return ans; } });
  await t.open();
  assert.deepStrictEqual(t.text("ps-msg"), ["No past session yet. A session you end shows up here."]);
  t.type("x");
  await t.fire(200);
  assert.deepStrictEqual(t.text("ps-msg"), ["No past session matches."]);
  ans = LIST(many(1), { unreadable: true });
  await t.open({ q: "" });
  assert.strictEqual(t.text("ps-status")[0], "The list could not be read. This is what is on disk.");
  assert.ok(t.row("T1"));

  // A server without the endpoints, or one that does not answer.
  for (const e of [err(404, "", "Not Found"), new TypeError("Failed to fetch")]) {
    const f = make({ list: () => { if (e.off) return LIST(many(1)); throw e; } });
    await f.open();
    assert.deepStrictEqual(f.text("ps-msg"), ["Past sessions could not be loaded.Try again"]);
    assert.strictEqual(f.cls("ps-row").length, 0);
    e.off = true;
    f.btn("Try again").focus();
    f.btn("Try again").click();
    await settle();
    assert.ok(f.row("T1"));
    assert.deepStrictEqual(f.text("ps-msg"), []);
  }
  const g = make({ list: () => ({}) });
  await g.open();
  assert.deepStrictEqual(g.text("ps-msg"), ["Past sessions could not be loaded.Try again"], "an answer that is no list");
});

test("a later read that fails keeps the rows and says so", async () => {
  let bad = false;
  const t = make({ list: () => { if (bad) throw err(500, "", "x"); return LIST(many(2)); } });
  await t.open();
  bad = true;
  t.box.now += 6000;
  await t.poll([{ id: "a" }]);
  assert.strictEqual(t.cls("ps-row").length, 2);
  assert.strictEqual(t.text("ps-msg")[0], "Past sessions could not be loaded.Try again");
});

// --- reading ---------------------------------------------------------------------------------------------------

test("typing asks once, 200 ms after the last key; the answer of an older search is dropped", async () => {
  const waits = [];
  const t = make({ list: (p) => { const w = later(); waits.push([p.q, w]); return w; } });
  t.open();
  await settle();
  waits[0][1].go(LIST([R(1)]));
  await settle();
  t.type("k");
  t.type("km");
  assert.strictEqual(waits.length, 1);
  await t.fire(200);
  assert.strictEqual(await t.fire(200), false, "one read for the two keys");
  assert.ok(t.row("T1"), "the rows stay until the answer");
  t.type("kms");
  await t.fire(200);
  assert.deepStrictEqual(waits.map((w) => w[0]), ["", "km", "kms"]);
  waits[2][1].go(LIST([R(3)]));
  await settle();
  waits[1][1].go(LIST([R(2)]));
  await settle();
  assert.deepStrictEqual(t.text("ps-title"), ["T3"]);
  // Also between a key and its read, and for a failure.
  t.type("kmsx");
  await t.fire(200);
  t.type("kmsxy");
  waits[3][1].fail(err(500, "", "x"));
  await settle();
  assert.deepStrictEqual(t.text("ps-title"), ["T3"]);
});

test("the project filter asks at once and keeps the search", async () => {
  const t = make({ rows: many(1) });
  await t.open({ q: "a" });
  const pick = t.el("past-project");
  assert.deepStrictEqual(pick.children.map((o) => [o.value, o.textContent]), [["", "All projects"], ["culipulse", "culipulse"], ["docs", "docs"]]);
  const first = pick.children[0];
  pick.value = "docs";
  pick.dispatchEvent({ type: "change" });
  await settle();
  assert.deepStrictEqual(params(t.box.calls.at(-1)), { q: "a", project: "docs", limit: "30", offset: "0" });
  same(pick.children[0], first, "an open list is not rebuilt");
});

test("Show more: 30 more each time, past the 100 of one request, and the keyboard goes on at the first new row", async () => {
  const t = make({ rows: many(125) });
  await t.open();
  assert.strictEqual(t.cls("ps-row").length, 30);
  for (const n of [60, 90, 120, 125]) {
    t.btn("Show more").focus();
    t.btn("Show more").click();
    t.btn("Show more").click();
    await settle();
    assert.strictEqual(t.cls("ps-row").length, n);
  }
  assert.strictEqual(t.btn("Show more"), undefined);
  same(t.doc.activeElement, t.fold("T121"));
  assert.deepStrictEqual(t.box.calls.slice(-2).map((u) => [params(u).limit, params(u).offset]), [["100", "0"], ["50", "100"]]);
  assert.strictEqual(t.box.calls.length, 1 + 1 + 1 + 2 + 2, "a double click asks once");
});

test("another set of live sessions reads the list again, at most every 5 s; the same set never does", async () => {
  const t = make({ rows: many(1), sessions: [{ id: "a" }] });
  await t.open();
  const n = () => t.box.calls.length;
  await t.poll([{ id: "a" }]);
  t.box.now += 60000;
  await t.poll([{ id: "a", activity: "working" }]);
  assert.strictEqual(n(), 1);
  await t.poll([{ id: "a", exited: true }]);
  assert.strictEqual(n(), 2);
  await t.poll([]);
  assert.strictEqual(n(), 2, "too soon");
  t.box.now += 5000;
  await t.poll([]);
  assert.strictEqual(n(), 3);
  t.box.closePage();
  t.box.now += 5000;
  await t.poll([{ id: "b" }]);
  assert.strictEqual(n(), 3, "a closed page asks nothing");
});

// --- an open row -----------------------------------------------------------------------------------------------

test("a row opens in place, several at once: the details are read then; the first message can be copied and scrolled by keyboard", async () => {
  const t = make({ rows: many(3), item: (p) => ({ first_message: "line 1\nline 2 of " + p.id, model: "claude-x", permission: "acceptEdits", started: ago(5) }) });
  await t.open();
  assert.strictEqual(t.box.calls.length, 1);
  t.fold("T1").click();
  assert.strictEqual(t.cls("ps-more", t.row("T1"))[0].textContent, "Reading…");
  t.fold("T2").click();
  await settle();
  assert.deepStrictEqual(t.box.calls.slice(1).map((u) => params(u)), [{ place: "box:p", id: "id-1" }, { place: "box:p", id: "id-2" }]);
  assert.deepStrictEqual(t.text("ps-first"), ["line 1\nline 2 of id-1", "line 1\nline 2 of id-2"]);
  assert.strictEqual(t.cls("ps-first")[0].tabIndex, 0);
  assert.deepStrictEqual(t.row("T1").querySelectorAll("dt").map((n) => n.textContent), ["Model", "Permissions", "Started", "Last activity"]);
  t.btn("Copy", t.row("T2")).click();
  assert.deepStrictEqual(t.box.copied, ["line 1\nline 2 of id-2"]);
  assert.strictEqual(t.fold("T1").getAttribute("aria-expanded"), "true");
  t.fold("T1").click();
  assert.deepStrictEqual([t.cls("ps-more").length, t.fold("T1").getAttribute("aria-expanded")], [1, "false"]);
});

test("details that could not be read say so and can be asked for again", async () => {
  let bad = true;
  const t = make({ rows: many(1), item: () => { if (bad) throw err(404, "", "x"); return { model: "claude-x" }; } });
  await t.open();
  t.fold("T1").click();
  await settle();
  assert.strictEqual(t.text("ps-quiet")[0], "The details could not be loaded.Try again");
  bad = false;
  t.btn("Try again").click();
  await settle();
  assert.strictEqual(t.body().querySelector("dd").textContent, "claude-x");
});

test("a repaint keeps the nodes, the focus, the open rows and the scroll", async () => {
  let rows = many(4);
  const t = make({ rows: () => rows, item: () => ({ first_message: "hello" }) });
  await t.open();
  t.fold("T2").click();
  await settle();
  const keep = { row: t.row("T2"), act: t.act("T2"), msg: t.cls("ps-first")[0] };
  t.body().scrollTop = 120;
  keep.act.focus();
  // A new row on top, T1 gone, T2's words changed.
  rows = [R(9), R(2, { title: "T2", state: "form", reason: "changed" }), R(3), R(4)];
  t.box.now += 60000;
  await t.poll([{ id: "a" }]);
  assert.deepStrictEqual(t.text("ps-title"), ["T9", "T2", "T3", "T4"]);
  same(t.row("T2"), keep.row);
  same(t.doc.activeElement, keep.act);
  same(t.cls("ps-first")[0], keep.msg, "the message keeps its own scroll");
  assert.strictEqual(t.body().scrollTop, 120);
  assert.deepStrictEqual([keep.act.textContent, t.text("ps-why")[0]], ["Resume…", "changed"]);
  // Its button goes: the row's own line takes the focus. The row goes: the one in its place does, never a button that starts something.
  rows = [R(9), R(2, { state: "off", reason: "gone" }), R(3), R(4)];
  t.box.now += 5000;
  await t.poll([]);
  same(t.doc.activeElement, t.fold("T2"));
  rows = [R(9), R(3), R(4)];
  t.box.now += 5000;
  await t.poll([{ id: "b" }]);
  same(t.doc.activeElement, t.fold("T3"));
});

// --- Resume ----------------------------------------------------------------------------------------------------

test("Resume: one POST on a double click, off at once, Resuming… after a second, then the pane as spawnSession opens it", async () => {
  const w = later();
  const t = make({ rows: many(2), post: () => w });
  await t.open();
  const b = t.act("T1");
  b.focus();
  b.click();
  b.click();
  await settle();
  assert.deepStrictEqual(t.box.posts, [["/api/past-sessions/resume", { place: "box:p", id: "id-1" }]]);
  assert.deepStrictEqual([b.textContent, b.getAttribute("aria-disabled"), b.getAttribute("aria-busy")], ["Resume", "true", "true"]);
  same(t.doc.activeElement, b, "the keyboard stays on it");
  assert.strictEqual(t.act("T2").getAttribute("aria-disabled"), null);
  await t.fire(1000);
  assert.strictEqual(b.textContent, "Resuming…");
  assert.strictEqual(t.run("currentPage()"), "past-page", "the page stays until the session is there");
  w.go({ id: "s7", name: "kms", cwd: "/home/user/culipulse" });
  await settle();
  assert.deepStrictEqual([t.box.opened, t.box.refreshed, t.run("currentPage()")], [[["s7", "kms"]], 1, ""]);
  assert.deepStrictEqual(t.box.toasts, [['Resumed "kms" in ~/culipulse', false]]);
});

test("the page and the palette on the same conversation start it once and both get the session; another place's same id is another one", async () => {
  const w = later();
  const t = make({ rows: many(1), post: (b) => (b.place === "box:p" ? w : { id: "other" }) });
  await t.open();
  const a = t.box.pastResume(R(1), t.act("T1"));
  const b = t.box.pastResume(R(1));
  await settle();
  assert.strictEqual(t.box.posts.length, 1);
  assert.strictEqual((await t.box.pastResume(R(1, { place: "host:default" }))).id, "other");
  assert.strictEqual(t.box.posts.length, 2);
  w.go({ id: "s7" });
  assert.deepStrictEqual([(await a).id, (await b).id], ["s7", "s7"]);
});

test("a refusal stays on its row, is said, and the list is read again; the next words of the server replace it", async () => {
  let row = R(1);
  const t = make({ rows: () => [row], post: () => { throw err(409, "conversation_busy", "this conversation is starting"); } });
  await t.open();
  t.act("T1").focus();
  t.act("T1").click();
  await settle();
  assert.deepStrictEqual(t.text("ps-why"), ["This conversation is starting"]);
  assert.strictEqual(t.el("past-say").textContent, "This conversation is starting");
  assert.deepStrictEqual([t.act("T1").textContent, t.act("T1").getAttribute("aria-disabled"), t.box.toasts, t.box.dialogs], ["Resume", null, [], []]);
  same(t.doc.activeElement, t.act("T1"));
  assert.strictEqual(t.box.calls.length, 2);
  row = R(1, { state: "off", reason: "The project culipulse is gone" });
  t.box.now += 5000;
  await t.poll([{ id: "z" }]);
  assert.deepStrictEqual(t.text("ps-why"), ["The project culipulse is gone"]);
});

test("a failure without a sentence, and one after the page was closed", async () => {
  let w = later();
  const t = make({ rows: many(1), post: () => w });
  await t.open();
  t.act("T1").click();
  await settle();
  w.fail(new TypeError("Failed to fetch"));
  await settle();
  assert.deepStrictEqual(t.text("ps-why"), ["This session could not be resumed. Try again."]);
  w = later();
  t.act("T1").click();
  await settle();
  t.box.closePage();
  w.fail(err(410, "resume_gone", "the private copy is gone"));
  await settle();
  assert.deepStrictEqual(t.box.toasts, [["The private copy is gone", true]]);
});

test("open: goes to the session, from the row and when the server says so", async () => {
  const t = make({ sessions: [{ id: "s2", name: "docs" }], rows: [R(1), R(2, { state: "open", session_id: "s2" })], post: () => { throw err(409, "conversation_open", "it is open", { session_id: "s2" }); } });
  await t.open();
  t.act("T2").click();
  assert.deepStrictEqual([t.box.opened, t.box.posts, t.run("currentPage()")], [[["s2", "docs"]], [], ""]);
  await t.open();
  t.act("T1").click();
  await settle();
  assert.deepStrictEqual([t.box.opened.length, t.box.posts.length, t.box.toasts], [2, 1, []]);
  assert.strictEqual(await t.box.pastResume(R(2, { state: "open", session_id: "s2" })), null);
  assert.strictEqual(t.box.opened.length, 3);
});

const LEFT = "The last session of this conversation has ended. End that session, then resume it from Past sessions.";

test("an agent that may still run: the sentence and a link stay on the row, until that session is ended", async () => {
  const t = make({ sessions: [{ id: "s2", name: "docs", exited: true }], rows: many(2), post: () => { throw err(409, "agent_left", LEFT, { session_id: "s2" }); } });
  await t.open();
  t.act("T1").click();
  await settle();
  assert.deepStrictEqual([t.box.opened, t.box.toasts, t.text("ps-why"), t.run("currentPage()")], [[], [], [LEFT], "past-page"]);
  assert.strictEqual(t.btn("Show that session", t.row("T2")), undefined);
  assert.ok(t.row("T1").querySelectorAll("button").every((b) => !b.querySelectorAll("button").length), "no button in a button");
  t.btn("Show that session", t.row("T1")).click();
  assert.deepStrictEqual(t.box.opened, [["s2", "docs"]]);
  await t.open();
  t.act("T1").click();
  await settle();
  t.box.now += 5000;
  await t.poll([]);
  assert.deepStrictEqual([t.text("ps-why"), t.btn("Show that session")], [[], undefined], "it is ended: the sentence is not true any more");
});

test("an agent that may still run, from the palette: a toast with the link", async () => {
  const t = make({ sessions: [{ id: "s2", name: "docs", exited: true }], post: () => { throw err(409, "agent_left", LEFT, { session_id: "s2" }); } });
  const links = [];
  t.box.showToast = (m, x) => links.push([m, x.link]);
  await t.box.pastResume(R(1));
  assert.deepStrictEqual([links.length, links[0][0], links[0][1].label, t.box.opened], [1, LEFT, "Show that session", []]);
  links[0][1].run();
  assert.deepStrictEqual(t.box.opened, [["s2", "docs"]]);
});

// --- a list that lacks something -------------------------------------------------------------------------------

const PART = "Some conversations are still being read.";
const tick = async (t, ms) => { t.box.now += ms; return t.fire(ms); };

test("a list that lacks a place says so instead of being empty, and is read again until it has all", async () => {
  let rows = [], more = { partial: true };
  const t = make({ list: () => LIST(rows, more) });
  await t.open();
  assert.deepStrictEqual([t.text("ps-msg"), t.btn("Try again")], [[PART], undefined]);
  rows = [R(1)];
  assert.strictEqual(await tick(t, 1500), true);
  assert.deepStrictEqual([t.text("ps-title"), t.text("ps-msg"), t.text("ps-status")[0]], [["T1"], [], PART]);
  t.fold("T1").focus();
  rows = [R(1), R(2)];
  more = {};
  await tick(t, 1500);
  assert.deepStrictEqual([t.text("ps-title"), t.text("ps-status").includes(PART), t.box.calls.length], [["T1", "T2"], false, 3]);
  same(t.doc.activeElement, t.fold("T1"));
  assert.strictEqual(await tick(t, 1500), false, "nothing more to ask");
  rows = [];
  t.type("zz");
  more = { partial: true };
  await t.fire(200);
  assert.deepStrictEqual(t.text("ps-msg"), [PART], "nor does a search claim that nothing matches");
});

test("a list that lacks a place: one read at a time, none while nobody looks or once the page is closed", async () => {
  let w = null;
  const t = make({ list: () => w || LIST([], { partial: true }) });
  await t.open();
  t.doc.hidden = true;
  await tick(t, 1500);
  await tick(t, 1500);
  assert.strictEqual(t.box.calls.length, 1);
  t.doc.hidden = false;
  w = later();
  await tick(t, 1500);
  assert.strictEqual(t.box.calls.length, 2);
  assert.strictEqual(await tick(t, 1500), false, "the next one waits for the answer");
  w.go(LIST([], { partial: true }));
  await settle();
  t.type("a"); // a search takes the place of the read to come
  assert.strictEqual(await tick(t, 1500), false);
  await t.fire(200);
  assert.strictEqual(t.box.calls.length, 3);
  t.box.closePage();
  await settle();
  await tick(t, 1500);
  assert.strictEqual(t.box.calls.length, 3);
});

test("a list that lacks a place and then fails says that it failed, not that it is being read or empty", async () => {
  let ans = LIST([], { partial: true });
  const t = make({ list: () => { if (ans instanceof Error) throw ans; return ans; } });
  await t.open();
  ans = err(500, "", "x");
  await tick(t, 1500);
  assert.deepStrictEqual(t.text("ps-msg"), ["Past sessions could not be loaded.Try again"]);
  ans = LIST([R(1)]);
  t.btn("Try again").click();
  await settle();
  assert.deepStrictEqual([t.text("ps-title"), t.text("ps-msg")], [["T1"], []]);
});

test("a list that still lacks a place after a minute stops asking and offers Try again", async () => {
  const t = make({ list: () => LIST(many(1), { partial: true }) });
  await t.open();
  let n = 0;
  while (await tick(t, 1500)) assert.ok(++n < 100);
  assert.strictEqual(n, 40);
  const line = t.cls("ps-status")[0];
  assert.ok(line.textContent.startsWith(PART));
  t.btn("Try again").click();
  await settle();
  assert.deepStrictEqual([t.box.calls.length, t.btn("Try again")], [42, undefined]);
  assert.strictEqual(await tick(t, 1500), true, "and it asks again for a while");
});

test("New session here opens New session on the folder, with the project only when there still is one", async () => {
  const t = make({ rows: [R(1, { state: "off", can_new: true }), R(2, { state: "off", can_new: true, project: "gone" })] });
  await t.open();
  t.act("T1").click();
  t.act("T2").click();
  await settle();
  assert.deepStrictEqual(t.box.dialogs, [["culipulse", { cwd: "/home/user/culipulse" }], [null, { cwd: "/home/user/culipulse" }]]);
  assert.deepStrictEqual(t.box.posts, []);
});

test("New session that does not open (another start is under way): the row says so, and nothing starts", async () => {
  const form = { agent: "culipulse", agent_locked: true, cwd: "/home/user/culipulse", runtime: "box", clone: false, account: "", options: {}, name: "", reason: "" };
  const t = make({ rows: [R(1, { state: "form", reason: "From before CuliBox kept this list" })], item: () => ({ form }) });
  t.box.openSpawnDialog = async () => false;
  await t.open();
  t.act("T1").click();
  await settle();
  assert.deepStrictEqual(t.text("ps-why"), ["Another session is starting. Try again when it is open."]);
  assert.deepStrictEqual(t.box.posts, []);
});

test("with the form: New session gets the server's form, and the sentence that asked for it", async () => {
  const form = { agent: "culipulse", agent_locked: true, cwd: "/home/user/culipulse", runtime: "box", clone: false, account: "default", options: {}, name: "", reason: "old words" };
  let item = { form };
  const t = make({ rows: [R(1, { state: "form", reason: "Permission mode is now Bypass" }), R(2)], item: () => item, post: () => { throw err(409, "needs_form", "this Host run would now drop GitHub"); } });
  await t.open();
  t.act("T1").click();
  await settle();
  t.act("T2").click();
  await settle();
  const want = (n, reason) => ["culipulse", { resume: { place: "box:p", id: "id-" + n, title: "T" + n, reason, form } }];
  assert.deepStrictEqual(t.box.dialogs, [want(1, "Permission mode is now Bypass"), want(2, "This Host run would now drop GitHub")]);
  assert.strictEqual(t.run("currentPage()"), "past-page", "the page is still there behind the dialog");
  item = { state: "off", reason: "The project culipulse is gone" };
  t.act("T1").click();
  await settle();
  assert.deepStrictEqual([t.box.dialogs.length, t.text("ps-why")[0]], [2, "The project culipulse is gone"]);
});

test("from the palette: the wait and a refusal are toasts, and another page is asked before anything starts", async () => {
  const t = make({ rows: many(1), post: () => { throw err(410, "resume_gone", "the folder this ran in is gone"); } });
  assert.strictEqual(await t.box.pastResume(R(1)), null);
  assert.deepStrictEqual([t.box.pending, t.box.toasts], [["Resuming…", "done"], [["The folder this ran in is gone", true]]]);
  const page = t.box.closePage;
  t.box.closePage = () => false; // a page with unsaved changes that stays
  assert.strictEqual(await t.box.pastResume(R(1)), null);
  assert.strictEqual(t.box.posts.length, 1);
  t.box.closePage = page;
  assert.strictEqual(await t.box.pastResume(R(1, { state: "off", can_new: true })), null, "an off row starts nothing");
  assert.strictEqual(t.box.posts.length, 1);
});
