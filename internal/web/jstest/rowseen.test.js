// rowseen.js: what this browser has looked at (the unread mark) and the age of a row's state.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const R = require("../static/rowseen.js");
const { attentionClass } = require("../static/attention.js");

const T1 = "2026-12-23T10:00:00Z", T2 = "2026-12-23T11:00:00Z";
const done = (id, t) => ({ id, attention: "done", activity: "idle", state_since: t });
const working = (id, t) => ({ id, activity: "working", state_since: t });
const step = (rec, list, looked, held) => R.seenStep(rec, list, new Set(looked || []), new Set(held || []));
const plain = (o) => JSON.parse(JSON.stringify(o));

test("seenStep: first sight counts as looked at, also for a finished one", () => {
  const r = step({}, [done("a", T1), working("b")]);
  assert.deepEqual(plain(r.rec), { a: { t: T1, u: false }, b: { t: "", u: false } });
  assert.equal(r.changed, true);
});

test("seenStep: a finish with a newer time marks, the same time does not, an older one does not", () => {
  const rec = step({}, [working("a", T1)]).rec;
  const marked = step(rec, [done("a", T2)]);
  assert.deepEqual(plain(marked.rec.a), { t: T2, u: true });
  const again = step(marked.rec, [done("a", T2)]);
  assert.equal(again.changed, false, "nothing to write");
  // A tab whose list is older than what is stored must not bring a cleared mark back.
  assert.deepEqual(plain(step({ a: { t: T2, u: false } }, [done("a", T1)]).rec.a), { t: T2, u: false });
  // Seen first without a time: a finish with a time marks.
  assert.equal(step({ a: { t: "", u: false } }, [done("a", T1)]).rec.a.u, true);
});

test("seenStep: working clears, a finish with no known time changes nothing", () => {
  assert.deepEqual(plain(step({ a: { t: T1, u: true } }, [working("a")]).rec.a), { t: T1, u: false });
  for (const u of [true, false]) {
    const r = step({ a: { t: T1, u } }, [done("a")]);
    assert.deepEqual(plain(r.rec.a), { t: T1, u }, "a restart keeps the old mark and adds none");
    assert.equal(r.changed, false);
  }
});

test("seenStep: a turn with a background task is not marked; an exited process is not a finish", () => {
  const bg = { id: "a", attention: "background", activity: "idle", need: "turn", background: true, state_since: T2 };
  assert.equal(step({ a: { t: T1, u: false } }, [bg]).rec.a.u, false);
  const gone = { id: "a", activity: "done", exited: true, state_since: T2 };
  assert.equal(step({ a: { t: T1, u: false } }, [gone]).rec.a.u, false);
});

test("seenStep: looked at clears, also the finish that happens on screen; held stays until it has left once", () => {
  const onScreen = step({ a: { t: T1, u: false } }, [done("a", T2)], ["a"]);
  assert.deepEqual(plain(onScreen.rec.a), { t: T2, u: false });
  const held = step({ a: { t: T1, u: true } }, [done("a", T1)], ["a"], ["a"]);
  assert.equal(held.rec.a.u, true);
  assert.deepEqual([...held.held], ["a"]);
  const left = step(held.rec, [done("a", T1)], [], held.held);
  assert.deepEqual([...left.held], []);
  assert.equal(left.rec.a.u, true);
  assert.equal(step(left.rec, [done("a", T1)], ["a"], left.held).rec.a.u, false);
});

test("seenStep: a mark set by hand on screen is let go by a new turn: working, or a later finish", () => {
  const w = step({ a: { t: T1, u: true } }, [working("a", T2)], ["a"], ["a"]);
  assert.deepEqual([...w.held], []);
  const later = step({ a: { t: T1, u: true } }, [done("a", T2)], ["a"], ["a"]);
  assert.deepEqual([...later.held], []);
  assert.deepEqual(plain(later.rec.a), { t: T2, u: false }, "it finished in front of the person");
});

test("opening a session from anywhere lets go of the mark set by hand while it was on screen", () => {
  const p = page();
  const list = [done("a", T1)];
  p.seenRun(list, new Set(["a"]));
  p.seenMark(list[0], true);
  p.seenRun(null, new Set(["a"]));
  assert.equal(p.seenUnread(list[0]), true);
  p.seenRelease("a");
  p.seenRun(null, new Set(["a"]));
  assert.equal(p.seenUnread(list[0]), false);
  const src = fs.readFileSync(path.join(__dirname, "../static/tabs.js"), "utf8");
  const body = src.slice(src.indexOf("function openTerminal("));
  const rel = body.indexOf("seenRelease(id)"), loop = body.indexOf("for (const c of cells)");
  assert.ok(rel > 0 && rel < loop, "before the pane is activated, which is what counts as looking");
});

test("seenStep: a sid off the list is dropped", () => {
  const r = step({ a: { t: T1, u: true }, gone: { t: T1, u: true } }, [done("a", T1)]);
  assert.deepEqual(Object.keys(r.rec), ["a"]);
  assert.equal(r.changed, true);
});

test("seenStep with no list (a focus or a pane change): clears what is looked at and nothing else", () => {
  const rec = { a: { t: T1, u: true }, b: { t: T1, u: true } };
  const r = step(rec, null, ["a", "nope"]);
  assert.deepEqual(plain(r.rec), { a: { t: T1, u: false }, b: { t: T1, u: true } });
});

// ---- the store --------------------------------------------------------------------------------------------------
// A page: rowseen.js in its own context over a storage the test may share between two of them.
function memStorage() {
  const m = new Map();
  const s = { writes: 0, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { s.writes++; m.set(k, String(v)); } };
  return s;
}
const SRC = fs.readFileSync(path.join(__dirname, "..", "static", "rowseen.js"), "utf8");
function page(storage) {
  const ctx = vm.createContext({ attentionClass, localStorage: storage, Date, JSON, Set, Object });
  vm.runInContext(SRC, ctx);
  return ctx;
}

test("two tabs: looking in one clears the other, and the other does not bring the mark back; no write without a change", () => {
  const store = memStorage();
  const a = page(store), b = page(store);
  const before = [working("s", T1)], after = [done("s", T2)];
  a.seenRun(before, new Set());
  a.seenRun(after, new Set());
  assert.equal(a.seenUnread(after[0]), true);
  assert.equal(b.seenUnread(after[0]), true);
  b.seenRun(after, new Set(["s"])); // looked at in b
  assert.equal(a.seenUnread(after[0]), false);
  const n = store.writes;
  a.seenRun(after, new Set());
  b.seenRun(after, new Set(["s"]));
  a.seenRun(null, new Set());
  assert.equal(store.writes, n, "nothing changed, nothing written");
  a.seenRun(before, new Set()); // a stale list
  assert.equal(b.seenUnread(after[0]), false);
});

test("stored junk reads as empty; a storage that throws is kept for this page load", () => {
  for (const raw of ["not json", "null", "[]", '{"v":2,"s":{}}', '{"v":1,"s":[]}', '{"v":1,"s":{"a":5,"b":{"t":1,"u":"x"}}}']) {
    const store = memStorage();
    store.setItem(R.SEEN_KEY, raw);
    assert.equal(page(store).seenUnread(done("a", T1)), false, raw);
  }
  for (const broken of [{ getItem: () => { throw new Error("no"); }, setItem: () => { throw new Error("no"); } },
    { getItem: () => null, setItem: () => { throw new Error("quota"); } }, undefined]) {
    const p = page(broken);
    p.seenRun([working("s", T1)], new Set());
    p.seenRun([done("s", T2)], new Set());
    assert.equal(p.seenUnread(done("s", T2)), true);
  }
});

test("Mark as unread: on the session on screen it sticks until it has left the screen once; off screen a look clears it", () => {
  const p = page(memStorage());
  const list = [done("s", T1)];
  p.seenRun(list, new Set(["s"]));
  assert.equal(p.seenCanMark(list[0]), true);
  p.seenMark(list[0], true);
  assert.equal(p.seenCanMark(list[0]), false, "already unread");
  p.seenRun(list, new Set(["s"]));
  p.seenRun(null, new Set(["s"]));
  assert.equal(p.seenUnread(list[0]), true);
  p.seenRun(list, new Set());
  p.seenRun(list, new Set(["s"]));
  assert.equal(p.seenUnread(list[0]), false);

  p.seenMark(list[0], false);
  p.seenRun(null, new Set(["s"]));
  assert.equal(p.seenUnread(list[0]), false, "the click that opens it clears it");
  assert.equal(p.seenCanMark(working("s")), false);
});

test("a session that was started again keeps its mark, and its start is no finish of its own (#495)", () => {
  const T3 = "2026-12-23T12:00:00Z";
  const p = page(memStorage());
  p.seenRun([working("u", T1), working("r", T1)], new Set());
  p.seenRun([done("u", T2), done("r", T2)], new Set(["r"])); // u is unread, r was looked at
  const u2 = done("u2", T3), r2 = done("r2", T3);
  p.seenTook("u", "u2", u2);
  p.seenTook("r", "r2", r2);
  for (const list of [[u2, r2], [u2, r2]]) {
    assert.deepEqual([p.seenUnread(u2), p.seenUnread(r2)], [true, false]);
    p.seenRun(list, new Set());
  }
  // Marked by hand while on screen: it stays until it has left the screen once, as before the restart.
  p.seenRun([r2], new Set(["r2"]));
  p.seenMark(r2, true);
  const r3 = done("r3", T3);
  p.seenTook("r2", "r3", r3);
  p.seenRun([r3], new Set(["r3"]));
  assert.equal(p.seenUnread(r3), true);
  // The number is another session's now: nothing of the old one is told of it.
  p.seenTook("r3", "", null);
  p.seenRun([done("r3", T3)], new Set());
  assert.equal(p.seenUnread(done("r3", T3)), false);
});

test("blocked wins over the mark: unread only while finished", () => {
  const p = page(memStorage());
  p.seenRun([working("s", T1)], new Set());
  p.seenRun([done("s", T2)], new Set());
  assert.equal(p.seenUnread({ id: "s", attention: "block", state_since: T2 }), false);
});

test("ageText", () => {
  const now = Date.parse("2026-12-23T12:00:00Z");
  const at = (sec) => new Date(now - sec * 1000).toISOString();
  for (const [since, want] of [[undefined, ""], ["", ""], ["junk", ""], [at(0), "now"], [at(59), "now"], [at(-500), "now"],
    [at(60), "1m"], [at(359), "5m"], [at(3599), "59m"], [at(3600), "1h"], [at(86399), "23h"], [at(86400), "1d"], [at(200000), "2d"]]) {
    assert.equal(R.ageText(since, now), want, String(since));
  }
});

// ---- the row ----------------------------------------------------------------------------------------------------
function domRow(p, name) {
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  p.document = doc;
  const li = doc.createElement("li");
  li.className = "drow";
  li.dataset.sid = "s";
  const nm = doc.createElement("button");
  nm.className = "nm";
  nm.textContent = name;
  li.append(p.rowSeenWrap(nm));
  return li;
}

test("the row: name and dot lead, the age is its own element, and paint changes both in place", () => {
  const p = page(memStorage());
  const li = domRow(p, "api");
  const box = li.children[0];
  assert.equal(box.className, "nmbox");
  assert.deepEqual(box.children.map((c) => c.className), ["nmlead", "ago"]);
  assert.deepEqual(box.children[0].children.map((c) => c.className), ["nm", "newdot"]);
  assert.equal(box.children[0].children[1].getAttribute("aria-hidden"), "true");
  const ago = li.querySelector(".ago"), nm = li.querySelector(".nm");
  const since = "2026-12-23T11:00:00Z", now = Date.parse(since) + 3 * 60000;
  const ul = new Node("ul"); ul.append(li);
  p.rowSeenPaint(li, done("s", since), now);
  assert.equal(ago.textContent, "3m");
  assert.equal(ago.title, "In this state since " + new Date(since).toLocaleString());
  assert.equal(li.classList.contains("is-unread"), false);
  assert.equal(nm.getAttribute("aria-label"), null);
  p.seenMark(done("s", since), false);
  p.paintRowsSeen(ul, [done("s", since)], now + 3600000);
  assert.equal(li.querySelector(".ago"), ago, "not rebuilt");
  assert.equal(ago.textContent, "1h");
  assert.equal(li.classList.contains("is-unread"), true);
  assert.equal(nm.getAttribute("aria-label"), "api, finished, not looked at yet");
  p.seenRun(null, new Set(["s"]));
  p.paintRowsSeen(ul, [done("s")], now);
  assert.equal(ago.textContent, "");
  assert.equal(ago.title, "");
  assert.equal(li.classList.contains("is-unread"), false);
  assert.equal(nm.getAttribute("aria-label"), null);
});

// ---- app.js: when the step runs ---------------------------------------------------------------------------------
test("app.js seenSync: the whole step only on a fresh list; a focus or a pane change only clears; nothing before the first list or on a phone", async () => {
  const app = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
  const cut = (name) => { const at = app.indexOf("\nfunction " + name + "("); assert.ok(at > 0, name); return app.slice(at, app.indexOf("\n}\n", at) + 3); };
  const runs = [];
  let width = 1280, looked = ["a"];
  const ctx = vm.createContext({
    window: { get innerWidth() { return width; } }, mobileActive: (w) => w <= 700, Date, lastSessions: [{ id: "a" }], sessionsLoaded: false,
    lookedAtIds: () => new Set(looked), seenRun: (list, ids) => { runs.push(list && list.length); ctx.last = [...ids]; }, Promise, paintRowsSeen() {}, $: () => null,
  });
  vm.runInContext("let seenQueued = false;" + cut("seenSync") + cut("seenLooked"), ctx);
  ctx.seenSync(true); ctx.seenLooked(); await null; await null;
  assert.deepEqual(runs, []);
  ctx.sessionsLoaded = true;
  ctx.seenSync(true); ctx.seenLooked(); await null; await null;
  assert.deepEqual(runs, [1, null]);
  // A reload puts a pane's tabs back one by one, each in front for a moment: only what is there in the end was looked at.
  looked = ["behind"]; ctx.seenLooked();
  looked = ["front"]; ctx.seenLooked();
  await null; await null;
  assert.deepEqual(runs, [1, null, null], "one step for the whole change");
  assert.deepEqual(ctx.last, ["front"]);
  width = 390;
  ctx.seenSync(true);
  assert.equal(runs.length, 3);
  assert.equal(app.split('addEventListener("focus", () => seenLooked())').length, 2, "one window focus listener");
});
