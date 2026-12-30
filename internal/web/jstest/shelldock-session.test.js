// #431: the shell dock's state belongs to its parent session. The pure half (shelldock.js): one state per parent
// (side, size, active shell, Hide, the shells in it, the shells closed from it), the shells a parent docks when it
// opens, the stored text (pruned, bounded, merged per session so two pages do not undo each other), and the move of a
// pre-#431 pane dock to the parents of the shells it held. The live half (the real Cell) is shelldock-cell.test.js.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const d = require("../static/shelldock.js");

const sess = (id, over) => Object.assign({ id, name: id }, over);
const st = (over) => Object.assign({ placement: "below", ratio: 0.4, active: null, hidden: false, ids: [], closed: [] }, over);

test("newKept: below, default size, shown, nothing in it", () => {
  assert.deepStrictEqual(d.newKept(), st());
  assert.notStrictEqual(d.newKept().ids, d.newKept().ids);
});

test("normalizeKept: anything stored becomes a well-formed state or null, never a throw", () => {
  for (const raw of [null, undefined, 7, "x", [], true]) assert.strictEqual(d.normalizeKept(raw), null);
  assert.deepStrictEqual(d.normalizeKept({}), st());
  assert.deepStrictEqual(
    d.normalizeKept({ placement: "left", ratio: "x", active: 5, hidden: "yes", ids: ["a", "", 3, "a", "b"], closed: ["c", "a", null] }),
    st({ ids: ["a", "b"], active: "a", closed: ["c"] }),
    "bad side and size fall back, repeats and non-ids go, a closed shell is never also in the dock, active falls back to the first",
  );
  assert.deepStrictEqual(d.normalizeKept({ placement: "right", ratio: 0.65, active: "b", hidden: true, ids: ["a", "b"] }),
    st({ placement: "right", ratio: 0.65, active: "b", hidden: true, ids: ["a", "b"] }));
  assert.strictEqual(d.normalizeKept({ ratio: 9 }).ratio, 0.8, "a size the splitter cannot draw is clamped");
});

test("normalizeKept keeps at most 20 shells and 20 closed marks, the newest", () => {
  const many = Array.from({ length: 25 }, (_, i) => "s" + i);
  const n = d.normalizeKept({ ids: many, closed: many.map((x) => "c" + x) });
  assert.strictEqual(n.ids.length, 20);
  assert.strictEqual(n.ids[0], "s5");
  assert.strictEqual(n.closed.length, 20);
  assert.strictEqual(n.closed[19], "cs24");
});

test("keptJoin: a new shell is appended and active; one already there is only activated; a closed mark goes", () => {
  assert.deepStrictEqual(d.keptJoin(null, "a"), st({ ids: ["a"], active: "a" }));
  const s0 = st({ placement: "right", ratio: 0.6, ids: ["a", "b"], active: "a", closed: ["c"] });
  assert.deepStrictEqual(d.keptJoin(s0, "c"), st({ placement: "right", ratio: 0.6, ids: ["a", "b", "c"], active: "c", closed: [] }));
  assert.deepStrictEqual(d.keptJoin(s0, "b").ids, ["a", "b"]);
  assert.strictEqual(d.keptJoin(s0, "b").active, "b");
  assert.deepStrictEqual(s0.ids, ["a", "b"], "the input is left alone");
});

test("keptJoin never trims the live state: a 21st shell keeps all 21 (only what is stored is trimmed)", () => {
  let k = null;
  for (let i = 0; i < 21; i++) k = d.keptJoin(k, "x" + i);
  assert.strictEqual(k.ids.length, 21, "a shell dropped here would stay attached and never be drawn");
  assert.strictEqual(k.ids[0], "x0");
  assert.strictEqual(d.normalizeKept(k).ids.length, 20, "the stored copy is bounded");
});

test("keptLeave: the shell goes, active moves left (else right), side and size stay; `closed` marks it", () => {
  const s0 = st({ placement: "right", ratio: 0.6, ids: ["a", "b", "c"], active: "b" });
  assert.deepStrictEqual(d.keptLeave(s0, "b"), st({ placement: "right", ratio: 0.6, ids: ["a", "c"], active: "a" }));
  assert.strictEqual(d.keptLeave(st({ ids: ["a", "b"], active: "a" }), "a").active, "b");
  assert.strictEqual(d.keptLeave(s0, "c").active, "b", "another shell leaving keeps the active one");
  assert.deepStrictEqual(d.keptLeave(s0, "b", true).closed, ["b"]);
  const empty = d.keptLeave(st({ placement: "right", ids: ["a"], active: "a" }), "a");
  assert.deepStrictEqual(empty, st({ placement: "right", ids: [], active: null }), "an emptied dock keeps its side for the next one");
  assert.strictEqual(d.keptLeave(null, "a"), null);
});

test("keptMembers: the kept shells first, in their order, then the parent's other running shells; closed and ended ones skipped", () => {
  const list = [
    sess("p"), sess("q"),
    sess("s1", { parent_id: "p" }), sess("s2", { parent_id: "p" }), sess("s3", { parent_id: "p" }),
    sess("s4", { parent_id: "p", exited: true }), sess("s5", { parent_id: "p", status: "exited" }), sess("s6", { parent_id: "p", stopped: true }),
    sess("s7", { parent_id: "q" }), sess("s8", { parent_id: "p" }),
  ];
  assert.deepStrictEqual(d.keptMembers(null, "p", list), ["s1", "s2", "s3", "s8"], "nothing kept: every running linked shell, in list order");
  const kept = st({ ids: ["s3", "s1", "s4", "s7", "gone"], closed: ["s2"] });
  assert.deepStrictEqual(d.keptMembers(kept, "p", list), ["s3", "s1", "s8"],
    "kept order first; an ended, foreign or vanished kept id is not docked; the closed one stays closed");
  assert.deepStrictEqual(d.keptMembers(null, "q", list), ["s7"]);
  assert.deepStrictEqual(d.keptMembers(null, "nobody", list), []);
  assert.deepStrictEqual(d.keptMembers(null, "p", null), []);
});

test("keptMembers: a shell of the session that had the number before is not docked with the one that has it now (#495)", () => {
  const list = [sess("p", { seat: "p@2" }), sess("s1", { parent_id: "p", parent_seat: "p@1" }), sess("s2", { parent_id: "p", parent_seat: "p@2" }), sess("s3", { parent_id: "p" })];
  assert.deepStrictEqual(d.keptMembers(st({ ids: ["s1", "s2"] }), "p", list), ["s2", "s3"]);
});

test("keptMembers: a kept shell that a reboot stopped keeps its place; one this browser never docked, or closed, is not brought in (#495)", () => {
  const stopped = (id) => sess(id, { parent_id: "p", exited: true, status: "exited", stopped: true });
  const list = [sess("p", { exited: true, status: "exited", stopped: true }), stopped("s1"), stopped("s2"), stopped("s3"), sess("s4", { parent_id: "p", exited: true, status: "exited" })];
  assert.deepStrictEqual(d.keptMembers(st({ ids: ["s2", "s4", "s1"], closed: ["s3"] }), "p", list), ["s2", "s1"]);
  assert.deepStrictEqual(d.keptMembers(null, "p", list), []);
  // Half of them run again: the kept order stays.
  const half = [sess("p"), stopped("s1"), sess("s2", { parent_id: "p" }), sess("s5", { parent_id: "p" })];
  assert.deepStrictEqual(d.keptMembers(st({ ids: ["s1", "s2"] }), "p", half), ["s1", "s2", "s5"]);
});

test("keptMembers: a shell another page or device is showing, that this browser never docked, is left there", () => {
  const list = [sess("p"), sess("s1", { parent_id: "p", attached: true }), sess("s2", { parent_id: "p", attached: true }), sess("s3", { parent_id: "p" })];
  assert.deepStrictEqual(d.keptMembers(null, "p", list), ["s3"], "attached elsewhere and never kept: not taken over");
  assert.deepStrictEqual(d.keptMembers(st({ ids: ["s2"] }), "p", list), ["s2", "s3"], "kept here: docked again, as before #431");
});

test("parseShellDocks: a stored map, pruned to listed parents and listed shells; garbage boots empty", () => {
  const list = [sess("p"), sess("q", { exited: true }), sess("s1", { parent_id: "p" })];
  const raw = JSON.stringify({ v: 1, s: {
    p: { placement: "right", ratio: 0.55, active: "s1", hidden: true, ids: ["s1", "gone"], closed: ["gone2"] },
    q: { placement: "right" },          // listed, ended: kept (a restart moves it to the new id)
    gone: { placement: "right" },       // not listed: dropped
  } });
  const m = d.parseShellDocks(raw, list);
  assert.deepStrictEqual([...m.keys()].sort(), ["p", "q"]);
  assert.deepStrictEqual(m.get("p"), st({ placement: "right", ratio: 0.55, active: "s1", hidden: true, ids: ["s1"], closed: [] }));
  for (const bad of [null, "", "{", "[]", "7", JSON.stringify({ v: 2, s: {} }), JSON.stringify({ v: 1, s: [] }), JSON.stringify({ v: 1, s: { p: "x" } })]) {
    let got;
    assert.doesNotThrow(() => { got = d.parseShellDocks(bad, list); }, String(bad));
    assert.strictEqual(got.size, 0, String(bad));
  }
});

test("parseShellDocks: a key named __proto__ is a plain entry, not the map's prototype", () => {
  const raw = '{"v":1,"s":{"__proto__":{"placement":"right"},"p":{"placement":"right"}}}';
  const m = d.parseShellDocks(raw, [sess("p"), sess("__proto__")]);
  assert.strictEqual(m.get("__proto__").placement, "right");
  assert.strictEqual(({}).placement, undefined);
});

test("shellDocksText: only this page's changed sessions are written over what is stored now", () => {
  // Another page stored A and B after this page booted; this page changed only C, and removed D.
  const stored = JSON.stringify({ v: 1, s: { A: st({ placement: "right" }), B: st({ ratio: 0.7 }), D: st() } });
  const mine = new Map([["A", st()], ["C", st({ placement: "right", ids: ["c1"], active: "c1" })]]);
  const out = JSON.parse(d.shellDocksText(stored, mine, new Set(["C", "D"])));
  assert.strictEqual(out.v, 1);
  assert.deepStrictEqual(Object.keys(out.s).sort(), ["A", "B", "C"]);
  assert.strictEqual(out.s.A.placement, "right", "the other page's A is not undone by this page's stale copy");
  assert.strictEqual(out.s.B.ratio, 0.7);
  assert.deepStrictEqual(out.s.C, st({ placement: "right", ids: ["c1"], active: "c1" }));
});

test("shellDocksText: nothing stored, or garbage stored, starts from empty", () => {
  for (const stored of [null, "", "{", JSON.stringify({ v: 9, s: { A: {} } })]) {
    const out = JSON.parse(d.shellDocksText(stored, new Map([["A", st()]]), new Set(["A"])));
    assert.deepStrictEqual(Object.keys(out.s), ["A"], String(stored));
  }
});

test("keptFromLegacy: a pre-#431 pane dock goes to the parent of each shell it held, with its side, size and active shell", () => {
  const list = [
    sess("p"), sess("q"), sess("x", { exited: true }),
    sess("s1", { parent_id: "p" }), sess("s2", { parent_id: "q" }), sess("s3", { parent_id: "p" }),
    sess("s4", { parent_id: "x" }), sess("s5"),
  ];
  const m = d.keptFromLegacy([{ placement: "right", ids: ["s1", "s2", "s3", "s4", "s5"], active: "s3", ratio: 0.6 }], list);
  assert.deepStrictEqual([...m.keys()].sort(), ["p", "q"], "a shell of an ended parent, or of none, goes nowhere");
  assert.deepStrictEqual(m.get("p"), st({ placement: "right", ratio: 0.6, ids: ["s1", "s3"], active: "s3" }));
  assert.deepStrictEqual(m.get("q"), st({ placement: "right", ratio: 0.6, ids: ["s2"], active: "s2" }));
});

test("keptFromLegacy: garbage docks are skipped, never thrown on", () => {
  const list = [sess("p"), sess("s1", { parent_id: "p" })];
  let m;
  assert.doesNotThrow(() => { m = d.keptFromLegacy([null, "x", { ids: "s1" }, { ids: ["s1"], placement: "left", ratio: "x" }], list); });
  assert.deepStrictEqual(m.get("p"), st({ ids: ["s1"], active: "s1" }));
  assert.strictEqual(d.keptFromLegacy(null, list).size, 0);
});

test("shellSpawnRoute: \"dock\" docks at the session's kept side (no side named); the phone and an unlinked shell are tabs", () => {
  assert.strictEqual(d.shellSpawnRoute("dock", false, true), "dock");
  assert.strictEqual(d.shellSpawnRoute("dock", true, true), "tab");
  assert.strictEqual(d.shellSpawnRoute("dock", false, false), "tab");
});
