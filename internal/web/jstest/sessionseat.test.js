// #495: a session started again has a new id. sessionseat.js says which id took over from which, by the seat the server
// hands on, and moves everything the page keeps by session id. These are its pure parts and what is stored.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const S = require("../static/sessionseat.js");

const T0 = Date.parse("2026-12-30T08:00:00Z");
const at = (min) => new Date(T0 + min * 60000).toISOString();
// A listed session: its id, when it was created (minutes after T0) and its seat, "<first id>@<ms>" (by default its own).
const row = (id, min, seat) => ({ id, created: at(min), seat: seat || id + "@" + (T0 + min * 60000) });
const seatOf = (id, min) => id + "@" + (T0 + min * 60000);

// steps: one page over several lists: the moves each list makes.
function steps(...lists) {
  let mem = new Map(), boot = true;
  return lists.map((l) => {
    const r = S.seatStep(mem, l, boot);
    mem = r.mem;
    boot = false;
    return r.moves;
  });
}

test("a session that takes over from another is a move from its id, once", () => {
  const A = seatOf("s1", 0);
  assert.deepStrictEqual(steps([row("s1", 0)], [row("s1", 0)], [row("s4", 9, A)], [row("s4", 9, A)], [row("s7", 12, A)]), [[], [], [["s1", "s4"]], [], [["s4", "s7"]]]);
});

test("a page that was away moves what it kept under every id the seat had, the newest first", () => {
  const A = seatOf("s1", 0);
  let r = S.seatStep(new Map(), [row("s1", 0)], true);
  r = S.seatStep(r.mem, [row("s4", 9, A)], false);
  const kept = S.seatParse(S.seatText(r.mem));
  assert.deepStrictEqual(S.seatStep(kept, [row("s7", 12, A)], true).moves, [["s4", "s7"], ["s1", "s7"]], "the later id's data stays when both have some");
  assert.deepStrictEqual(S.seatStep(kept, [row("s4", 9, A)], true).moves, [["s1", "s4"]], "another page of the browser may have written the old id since");
});

test("a page that never saw the session before its restart takes the first id from the seat", () => {
  assert.deepStrictEqual(S.seatStep(new Map(), [row("s4", 9, seatOf("s1", 0))], true).moves, [["s1", "s4"]]);
});

test("a list asked for before the restart is older; the page does not go back to it", () => {
  const A = seatOf("s1", 0);
  const mem = S.seatStep(new Map(), [row("s4", 9, A)], true).mem;
  assert.strictEqual(S.seatOlder(mem, [row("s1", 0), row("s2", 1)]), true);
  assert.strictEqual(S.seatOlder(mem, [row("s4", 9, A)]), false);
  assert.strictEqual(S.seatOlder(mem, [row("s7", 12, A)]), false);
  assert.strictEqual(S.seatOlder(mem, []), false, "a session that is gone is no older list");
  assert.strictEqual(S.seatOlder(mem, [row("s1", 0), row("s4", 9, A)]), false, "both listed: the newer one has the seat");
});

test("the server's clock was set back: the list that still looks old when asked for again is right, and the ones after it look old no more", () => {
  const A = seatOf("s1", 30);
  let r = S.seatStep(new Map(), [row("s1", 30)], true);
  const list = [row("s4", 2, A)];
  assert.strictEqual(S.seatOlder(r.mem, list), true, "asked for once more");
  r = S.seatStep(r.mem, list, false);
  assert.deepStrictEqual(r.moves, [["s1", "s4"]]);
  const stored = S.seatMerge(new Map([[A, { id: "s1", at: T0 + 30 * 60000, was: [] }]]), r.mem);
  assert.strictEqual(stored.get(A).id, "s4", "what is stored does not take it back");
  assert.strictEqual(S.seatOlder(stored, list), false);
  assert.strictEqual(S.seatOlder(stored, [row("s7", 5, A)]), true, "one more request at the next restart, no more");
});

test("a number used again: the old session's things go with it, and never to the new one", () => {
  const A = seatOf("s1", 0), B = seatOf("s1", 20);
  // s1 was restarted as s4, and a new session got the number s1 in the same list
  assert.deepStrictEqual(steps([row("s1", 0)], [row("s4", 19, A), row("s1", 20, B)])[1], [["s1", "s4"]]);
  // s1 ended and is gone; another session has its number now
  assert.deepStrictEqual(steps([row("s1", 0)], [row("s1", 20, B)])[1], [["s1", ""]]);
  assert.deepStrictEqual(steps([row("s1", 0)], [], [row("s1", 20, B)], [row("s1", 20, B)]), [[], [], [["s1", ""]], []]);
});

test("an older CuliBox in between forgets the seats: the session with the same number and the same time is the same one", () => {
  const A = seatOf("s1", 0);
  let r = S.seatStep(new Map(), [row("s1", 0)], true);
  r = S.seatStep(r.mem, [row("s4", 19, A)], false); // s1 was started again as s4; the older CuliBox drops the seat, the next one makes s4 its own
  const own = seatOf("s4", 19);
  for (const boot of [true, false]) {
    let n = S.seatStep(r.mem, [row("s4", 19)], boot);
    assert.deepStrictEqual(n.moves, boot ? [["s1", "s4"]] : [], "nothing of it goes: a page that has just been opened looks under its earlier number too");
    assert.deepStrictEqual([...n.mem.keys()], [own]);
    n = S.seatStep(S.seatMerge(r.mem, n.mem), [row("s4", 19)], false); // what is stored still names the old seat
    assert.deepStrictEqual(n.moves, [], "nor at the next list");
    assert.deepStrictEqual(S.seatStep(n.mem, [row("s6", 30, own)], false).moves, [["s4", "s6"]], "and it goes on with the next restart, once");
    const kept = S.seatMerge(r.mem, n.mem); // what the page goes on with once it has stored it
    assert.deepStrictEqual([...kept.keys()], [own], "one session is there once");
    assert.deepStrictEqual(S.seatStep(kept, [row("s6", 30, own)], false).moves, [["s4", "s6"]]);
  }
  // Another time is another session with the number, and no time says nothing.
  assert.deepStrictEqual(S.seatStep(r.mem, [row("s4", 40)], false).moves, [["s4", ""]]);
  const none = new Map([[A, { id: "s4", at: 0, was: [] }]]);
  assert.deepStrictEqual(S.seatStep(none, [{ id: "s4", created: "", seat: "s4@0" }], false).moves, [["s4", ""]]);
  // Both seats are known already: the earlier numbers of both are.
  const both = new Map([[A, { id: "s4", at: T0 + 19 * 60000, was: ["s1"] }], [own, { id: "s4", at: T0 + 19 * 60000, was: ["s3"] }]]);
  assert.deepStrictEqual([...S.seatStep(both, [row("s4", 19)], false).mem], [[own, { id: "s4", at: T0 + 19 * 60000, was: ["s1", "s3"] }]]);
});

test("what the seat's older numbers kept is left alone once another session has the number", () => {
  const A = seatOf("s1", 0), B = seatOf("s1", 20);
  let r = S.seatStep(new Map(), [row("s1", 0)], true);
  r = S.seatStep(r.mem, [row("s4", 19, A)], false);
  r = S.seatStep(r.mem, [row("s4", 19, A), row("s1", 20, B)], false);
  assert.deepStrictEqual(r.moves, []);
  const again = S.seatStep(S.seatParse(S.seatText(r.mem)), [row("s4", 19, A), row("s1", 20, B)], true);
  assert.deepStrictEqual(again.moves, [], "a reload does not take the new session's things");
  // and a page with no memory, which only has the seat's first id to go by
  assert.deepStrictEqual(S.seatStep(new Map(), [row("s4", 19, A), row("s1", 20, B)], true).moves, []);
});

test("a stored entry of a session long gone does not wipe the one that has its number", () => {
  const B = seatOf("s1", 20);
  const mem = new Map([[seatOf("s1", 0), { id: "s1", at: T0, was: [] }], [B, { id: "s1", at: T0 + 20 * 60000, was: [] }]]);
  assert.deepStrictEqual(S.seatStep(mem, [row("s1", 20, B)], true).moves, []);
});

test("numbers that move on at once: out of a number before into it, and a ring drops what nobody can place", () => {
  const A = seatOf("s1", 0), B = seatOf("s2", 0);
  const start = [row("s1", 0), row("s2", 0)];
  assert.deepStrictEqual(steps(start, [row("s2", 9, A), row("s5", 9, B)])[1], [["s2", "s5"], ["s1", "s2"]]);
  assert.deepStrictEqual(steps(start, [row("s2", 9, A), row("s1", 9, B)])[1], [["s1", ""], ["s2", ""]]);
});

test("a session without a seat, a bad row and a bad time move nothing", () => {
  assert.deepStrictEqual(steps([{ id: "s1" }, null, { seat: "x@1" }, { id: "s2", seat: "s2@0", created: "?" }], [{ id: "s3" }]), [[], []]);
});

test("the memory: at most ten earlier ids, the entries of listed sessions kept, bad text is an empty one", () => {
  const A = seatOf("s1", 0);
  let r = { mem: new Map() };
  for (let i = 1; i < 20; i++) r = S.seatStep(r.mem, [row("s" + i, i, A)], i === 1);
  assert.deepStrictEqual(r.mem.get(A).was, ["s9", "s10", "s11", "s12", "s13", "s14", "s15", "s16", "s17", "s18"]);
  const many = Array.from({ length: 260 }, (_, i) => row("m" + i, i));
  const full = S.seatStep(new Map(), many, true).mem;
  assert.strictEqual(S.seatStep(full, many.slice(0, 5), false).mem.size, 200);
  assert.ok(many.slice(0, 5).every((s) => S.seatStep(full, many.slice(0, 5), false).mem.has(s.seat)), "a listed session is never forgotten");
  for (const bad of [null, "", "{", "[]", '{"v":2,"s":{}}', '{"v":1,"s":[]}', '{"v":1,"s":{"a@1":{"id":4}}}']) assert.strictEqual(S.seatParse(bad).size, 0);
  assert.deepStrictEqual([...S.seatParse('{"v":1,"s":{"a@1":{"id":"a","at":1,"was":["b",5,"b"]}}}')], [["a@1", { id: "a", at: 1, was: ["b"] }]]);
});

test("two pages of a browser store one memory: the later holder, with the earlier ids of both", () => {
  const A = seatOf("s1", 0);
  const m = (id, min, was) => new Map([[A, { id, at: T0 + min * 60000, was }]]);
  assert.deepStrictEqual([...S.seatMerge(m("s7", 12, ["s4"]), m("s4", 9, ["s1"]))], [[A, { id: "s7", at: T0 + 12 * 60000, was: ["s1", "s4"] }]]);
  assert.deepStrictEqual([...S.seatMerge(m("s4", 9, ["s1"]), m("s7", 12, []))], [[A, { id: "s7", at: T0 + 12 * 60000, was: ["s1", "s4"] }]]);
});

// ---- what is stored by session id ----

const dockSt = (over) => Object.assign({ placement: "below", ratio: 0.4, active: null, hidden: false, ids: [], closed: [] }, over);

// Everything this browser keeps for session s1 (its shell sh1 docked, s2 beside it), as the page writes it.
function kept() {
  const note = { id: "n1", path: "/w/a.go", rel: "a.go", side: "new", line: 3, quote: "x", text: "why", status: "pending", outdated: false, at: 5 };
  return {
    "agent-box:layout": { v: 1, cap: 4, focused: 1, maximized: 0, max: { half: "shell", wasMax: false, files: true, paneFiles: false }, cells: [
      { tabs: [{ id: "s2" }, { path: "/w/a.go", scroll: 4 }, { id: "s1" }, { path: "/tmp/x", box: "s1", scroll: 0 }], active: 2 },
      { tabs: [{ id: "s3" }], active: 0, dock: { ids: ["s1"], active: "s1" } }] },
    "agent-box:shellDocks": { v: 1, s: { s1: dockSt({ placement: "right", ratio: 0.6, ids: ["sh1"], active: "sh1", half: "shell" }), s2: dockSt({ ids: ["q", "s1"], closed: ["w"], active: "s1" }) } },
    "agent-box:dockTabs": { v: 1, open: true, sessions: {
      s1: { tabs: [{ key: "v:/w/a.go", path: "/w/a.go", box: null, scroll: 9, preview: false }, { key: "b:s1:/tmp/x", path: "/tmp/x", box: "s1", scroll: 0, preview: true }], active: "b:s1:/tmp/x" },
      s2: { tabs: [{ key: "b:s1:/tmp/y", path: "/tmp/y", box: "s1", scroll: 0, preview: false }], active: "b:s1:/tmp/y" } } },
    "agent-box:notes": { v: 1, sessions: { s1: { notes: [note] }, s2: { notes: [note] } } },
    "agent-box:reviewed": { v: 1, sessions: { s1: { marks: { "/w/a.go": { path: "/w/a.go", fp: "f", at: 1, seen: 2 } } } } },
    "agent-box:dockFollow": { s1: true, s2: true },
    "agent-box:changesScope": { s1: "branch", s2: "head" },
  };
}

function storage(o) {
  const m = new Map(Object.entries(o).map(([k, v]) => [k, JSON.stringify(v)]));
  return { m, writes: 0, getItem: (k) => (m.has(k) ? m.get(k) : null), setItem(k, v) { this.writes++; m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
}
const read = (st) => Object.fromEntries([...st.m].map(([k, v]) => [k, JSON.parse(v)]));

test("everything stored for s1 is s4's afterwards, and nothing else changed", () => {
  const st = storage(kept());
  S.seatStored(st, "s1", "s4");
  const want = JSON.parse(JSON.stringify(kept()).replaceAll('"s1"', '"s4"').replaceAll("b:s1:", "b:s4:"));
  assert.deepStrictEqual(read(st), want);
});

test("a number nobody has: what is stored under it goes, and only that", () => {
  const st = storage(kept());
  S.seatStored(st, "s1", "");
  const o = read(st);
  assert.ok(![...st.m.values()].some((v) => /"s1"|b:s1:/.test(v)), "s1 is named nowhere");
  assert.deepStrictEqual(o["agent-box:layout"].cells, [{ tabs: [{ id: "s2" }, { path: "/w/a.go", scroll: 4 }], active: 0 }, { tabs: [{ id: "s3" }], active: 0, dock: { ids: [], active: null } }]);
  assert.deepStrictEqual(o["agent-box:shellDocks"].s, { s2: dockSt({ ids: ["q"], closed: ["w"], active: "q" }) });
  assert.deepStrictEqual(o["agent-box:dockTabs"].sessions, { s2: { tabs: [], active: null } });
  assert.deepStrictEqual(o["agent-box:dockFollow"], { s2: true });
});

test("a session that has something under its new id keeps that, and is in one pane only", () => {
  const o = kept();
  o["agent-box:layout"].cells[1].tabs.push({ id: "s4" });
  o["agent-box:shellDocks"].s.s4 = dockSt({ ratio: 0.3 });
  o["agent-box:dockFollow"].s4 = false;
  const st = storage(o);
  S.seatStored(st, "s1", "s4");
  const n = read(st);
  assert.deepStrictEqual(n["agent-box:layout"].cells.map((c) => c.tabs.map((t) => t.id || t.path)), [["s2", "/w/a.go", "/tmp/x"], ["s3", "s4"]]);
  assert.strictEqual(n["agent-box:shellDocks"].s.s4.ratio, 0.3);
  assert.strictEqual(n["agent-box:dockFollow"].s4, false);
});

test("the front tab stays the front tab when one before it goes", () => {
  const o = { v: 1, cap: 1, focused: 0, maximized: null, cells: [{ tabs: [{ id: "s1" }, { id: "s2" }, { id: "s4" }], active: 1 }] };
  assert.strictEqual(S.seatLayoutTook(o, "s1", "s4"), true);
  assert.deepStrictEqual(o.cells, [{ tabs: [{ id: "s2" }, { id: "s4" }], active: 0 }]);
});

test("nothing kept for the id, bad text or no storage: nothing is written and nothing throws", () => {
  const st = storage(kept());
  S.seatStored(st, "s9", "s4");
  assert.strictEqual(st.writes, 0);
  const bad = storage({});
  for (const k of Object.keys(kept())) bad.m.set(k, k === "agent-box:layout" ? '{"v":1,"cells":[null,{"tabs":[null,3]}]}' : "[3");
  bad.m.set("agent-box:shellDocks", '{"v":1,"s":{"s1":4,"s2":{"ids":"s1"}}}');
  bad.m.set("agent-box:dockTabs", '{"v":1,"sessions":{"s2":null,"s3":{"tabs":[null]}}}');
  S.seatStored(bad, "s1", "s4");
  S.seatStored(null, "s1", "s4");
  S.seatStored({ getItem() { throw new Error("off"); } }, "s1", "s4");
});

test("every key the page stores under is either moved with a session or known to hold none", () => {
  // A new key fails here until it is put in one of the two: what is kept by session id must follow the session (#495).
  const none = {
    "agent-box:lastSpawn": "", "agent-box:spawnTried": "", "agent-box:recentWorkspaces": "", "agent-box:notify": "", "agent-box:deskNameSeen:": "", "agent-box:recentProfiles": "",
    "agent-box:wsCollapsed": "folders", "agent-box:revealOpenFile": "", "agent-box:dockSections": "", "agent-box:drawerSize": "", "agent-box:gitLast": "by root", "agent-box:imageBannerDismissed": "",
    "agent-box:mobileScreen": "", "agent-box:panesCollapsed": "", "agent-box:sidebarSplit": "", "agent-box:sidebarWidth": "", "agent-box:spawnChoices": "", "agent-box:steerRail": "",
    "agent-box:tree-expanded": "folders", "agent-box:upgradeBannerDismissed": "", "agent-box:upgradeBannerClosedJob": "", "agent-box:upgradeDoctorClosed": "", "culibox.spawnShareDraft": "",
    "culibox:openSession": "a link being followed, one login long", "agent-box:fontPrefs": "", "agent-box:viewerPrefs": "", "agent-box:notify:block": "", "agent-box:notify:done": "", "agent-box:notify:ended": "", "agent-box:notify:message": "",
    "agent-box:notify:chime": "", "agent-box:seen": "rowseen.js reads it on every use and moves it itself (seenTook)", "culibox:seats": "this memory", "culibox:serversFolded": "",
  };
  const dir = path.join(__dirname, "..", "static");
  const moved = S.SEAT_STORES.map((x) => x.key);
  const unknown = [];
  for (const f of fs.readdirSync(dir).filter((x) => x.endsWith(".js"))) {
    for (const m of fs.readFileSync(path.join(dir, f), "utf8").matchAll(/"((?:agent-box:|culibox[:.])[A-Za-z:-]+)"/g)) {
      if (!moved.includes(m[1]) && !(m[1] in none)) unknown.push(f + " " + m[1]);
    }
  }
  assert.deepStrictEqual(unknown, []);
});

// Two pages of one browser: both see the restart, one after the other, and what is stored has moved once.
function notesPages() {
  const vm = require("node:vm");
  const m = new Map();
  const ls = { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: (k) => { m.delete(k); } };
  const page = () => {
    const timers = [];
    const ctx = vm.createContext({ console, localStorage: ls, setTimeout: (f) => timers.push(f), clearTimeout: (i) => { timers[i - 1] = null; },
      window: { addEventListener() {} }, document: {}, lastSessions: [], selBarAddAction() {} });
    for (const f of ["sessionseat.js", "notesmodel.js", "editornotes.js"]) vm.runInContext(fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8"), ctx, { filename: f });
    const run = (code) => vm.runInContext(code, ctx);
    return {
      run, flush: () => { for (const f of timers.splice(0)) if (f) f(); },
      poll: (l) => { ctx.lastSessions = JSON.parse(JSON.stringify(l)); run("seatSync(lastSessions); notesLoad(lastSessions.map((s) => s.id))"); },
      texts: (sid) => JSON.parse(run("JSON.stringify(notesFor(" + JSON.stringify(sid) + ").map((n) => n.text))")),
    };
  };
  return { m, page };
}
const note = (id, text) => JSON.stringify({ id, path: "/w/a.go", rel: "a.go", side: "new", line: 3, quote: "x", text, status: "pending", outdated: false, at: 5 });

test("notes: a page that lies behind another one of the browser does not store its own list over the other's", () => {
  const { m, page } = notesPages();
  const before = [row("s1", 0)], after = [row("s4", 60, seatOf("s1", 0))];
  const a = page(), b = page();
  b.poll(before);
  a.poll(before);
  a.run("ntSet('s1', [" + note("n1", "stored") + "])");
  a.flush();
  a.run("ntSet('s1', [" + note("n1", "stored") + "," + note("n2", "not stored yet") + "])");
  a.poll(after);
  a.flush();
  const kept = m.get("agent-box:notes");
  b.poll(after);
  b.flush();
  assert.strictEqual(m.get("agent-box:notes"), kept, "the page behind has nothing to say");
  const c = page();
  c.poll(after);
  assert.deepStrictEqual([c.texts("s4"), c.texts("s1")], [["stored", "not stored yet"], []]);
});

test("notes: one stored under the old number after another page has moved them is kept, and only then does it count as changed", () => {
  const { m, page } = notesPages();
  const at = (id, min) => [row(id, min, seatOf("s1", 0))];
  const a = page(), b = page();
  for (const p of [a, b]) p.poll([row("s1", 0)]);
  a.run("ntSet('s1', [" + note("n1", "first") + "])");
  a.flush();
  b.poll(at("s4", 60)); // hears of it first
  a.run("ntSet('s1', [" + note("n1", "first") + "," + note("n2", "typed in between") + "])");
  a.flush();
  a.poll(at("s4", 60));
  a.flush();
  const read = () => { const c = page(); c.poll([row("s4", 60, seatOf("s1", 0))]); return c.texts("s4"); };
  assert.deepStrictEqual(read(), ["first", "typed in between"]);
  // The next restart, with nothing in between: b's change stays.
  b.poll(at("s7", 90));
  b.run("ntSet('s7', [" + note("n3", "of the other page, about s4") + "])");
  b.flush();
  // Something else that is stored under both numbers is no reason to store the notes again.
  m.set("agent-box:shellDocks", JSON.stringify({ s: { s4: {}, s7: {} } }));
  const kept = m.get("agent-box:notes");
  a.poll(at("s7", 90));
  a.flush();
  assert.strictEqual(m.get("agent-box:notes"), kept);
});
