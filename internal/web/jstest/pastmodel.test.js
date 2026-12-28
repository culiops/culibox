"use strict";
// pastmodel.js: the words of the Past sessions page. The clock tests need one time zone with a clock change: Paris goes from UTC+1 to
// UTC+2 on 2026-03-29 (a day of 23 hours) and back on 2026-10-25 (25 hours).
process.env.TZ = "Europe/Paris";
const test = require("node:test");
const assert = require("node:assert");
const m = require("../static/pastmodel.js");

globalThis.window = { HOME_DIR: "/home/user" };

const at = (...a) => new Date(...a).getTime(); // local parts
const iso = (ms) => new Date(ms).toISOString();
const R = (id, ms, more) => Object.assign({ place: "p", id, title: "T " + id, project: "culipulse", tier: "box", cwd: "/home/user/culipulse", last_activity: ms === undefined ? "" : iso(ms), state: "ready" }, more);
const groups = (rows, now) => m.psGroups(rows, now).map((g) => [g.label, g.rows.map((r) => r.id)]);

test("groups follow the local calendar day, across midnight", () => {
  const now = at(2026, 5, 10, 0, 20);
  assert.deepStrictEqual(groups([
    R("a", at(2026, 5, 10, 0, 5)), R("b", at(2026, 5, 9, 23, 50)), R("c", at(2026, 5, 9, 0, 0)), R("d", at(2026, 5, 8, 23, 59)),
    R("e", at(2026, 5, 3, 0, 1)), R("f", at(2026, 5, 2, 23, 59)), R("g"),
  ], now), [["Today", ["a"]], ["Yesterday", ["b", "c"]], ["Last 7 days", ["d", "e"]], ["Older", ["f", "g"]]]);
  assert.deepStrictEqual(groups([], now), []);
});

test("a clock change moves no row to another day", () => {
  // 29 March has 23 hours, 25 October has 25.
  assert.deepStrictEqual(groups([R("a", at(2026, 2, 29, 0, 30)), R("b", at(2026, 2, 28, 23, 30))], at(2026, 2, 30, 0, 10)), [["Yesterday", ["a"]], ["Last 7 days", ["b"]]]);
  const late = at(2026, 9, 25, 23, 55);
  assert.deepStrictEqual(groups([R("a", at(2026, 9, 25, 0, 5)), R("b", at(2026, 9, 24, 23, 55))], late), [["Today", ["a"]], ["Yesterday", ["b"]]]);
  assert.strictEqual(m.psAgo(iso(at(2026, 9, 25, 0, 0)), late), "24 h ago", "24 hours ago and still today");
  assert.strictEqual(m.psAgo(iso(at(2026, 2, 28, 23, 30)), at(2026, 2, 30, 0, 10)), "23 h ago", "the hours that really went by");
  assert.strictEqual(m.psAgo(iso(at(2026, 2, 28, 23, 30)), at(2026, 2, 30, 0, 40)), "2 days ago");
});

test("how long ago", () => {
  const now = at(2026, 5, 10, 12, 0);
  const min = 60000, h = 60 * min;
  for (const [ms, text] of [[-5 * min, "just now"], [0, "just now"], [40 * min, "40 min ago"], [3 * h, "3 h ago"], [23 * h, "23 h ago"], [25 * h, "1 day ago"], [96 * h, "4 days ago"], [24 * 21 * h, "3 weeks ago"]]) {
    assert.strictEqual(m.psAgo(iso(now - ms), now), text);
  }
  for (const v of ["", undefined, null, "soon", "0001-01-01T00:00:00Z"]) assert.strictEqual(m.psAgo(v, now), "");
});

test("each state has its button, and an unknown one has none", () => {
  const b = (o) => m.psButton(o);
  assert.deepStrictEqual(b({ state: "ready" }), { label: "Resume", act: "resume" });
  assert.deepStrictEqual(b({ state: "form" }), { label: "Resume…", act: "form" });
  assert.deepStrictEqual(b({ state: "open", session_id: "s1" }), { label: "Open", act: "open" });
  assert.deepStrictEqual(b({ state: "off", can_new: true }), { label: "New session here", act: "new" });
  for (const o of [{ state: "open" }, { state: "off" }, { state: "off", can_new: "yes" }, { state: "new-one" }, {}, null]) assert.strictEqual(b(o), null, JSON.stringify(o));
});

test("the second line: project, tier word, folder, age; what is not known is left out", () => {
  const now = at(2026, 5, 10, 12, 0);
  assert.strictEqual(m.psSub(R("a", now - 40 * 60000), now), "culipulse · box · ~/culipulse · 40 min ago");
  assert.strictEqual(m.psSub(R("a", now, { tier: "copy" }), now), "culipulse · private copy · ~/culipulse · just now");
  assert.strictEqual(m.psSub({ tier: "host", cwd: "/home/user" }, now), "host · ~");
  assert.strictEqual(m.psSub({ tier: "constructor" }, now), "");
  assert.strictEqual(m.psTitle({ title: " " }), "No title");
});

test("the first line: the session's name when it has one, then the conversation's title", () => {
  assert.strictEqual(m.psTitle({ title: "An agent loop", name: "ai-agent" }), "ai-agent · An agent loop");
  assert.strictEqual(m.psTitle({ title: "An agent loop" }), "An agent loop");
  assert.strictEqual(m.psTitle({ title: "", name: "ai-agent" }), "ai-agent");
  assert.strictEqual(m.psTitle({ title: "ai-agent ", name: " ai-agent" }), "ai-agent", "a conversation that could not be read has the name as its title");
  assert.strictEqual(m.psTitle({ title: "T", name: 7 }), "T");
});

test("a conversation is named by its place and its id, and listed once", () => {
  const rows = m.psRows([R("a"), R("a", undefined, { place: "q" }), R("a"), { id: "x" }, null, "s", { place: "p" }]);
  assert.deepStrictEqual(rows.map((r) => r.place + r.id), ["pa", "qa"]);
  assert.deepStrictEqual(m.psRows({ a: 1 }), []);
});

test("a search is cut to 200 bytes between characters, and always fits a URL", () => {
  assert.strictEqual(m.psSearch("  kms  "), "kms");
  assert.strictEqual(m.psSearch("ế".repeat(100)), "ế".repeat(66)); // 3 bytes each
  assert.strictEqual(Buffer.byteLength(m.psSearch("a" + "😀".repeat(60))), 197);
  const half = m.psSearch("a\ud83d");
  assert.strictEqual(half, "a");
  assert.strictEqual(m.psListPath("a&b", "p q", 30, 0), "/api/past-sessions?q=a%26b&project=p%20q&limit=30&offset=0");
  assert.strictEqual(m.psItemPath({ place: "host:a/b", id: "1&2" }), "/api/past-sessions/item?place=host%3Aa%2Fb&id=1%262");
});

test("the line about conversations that are not listed", () => {
  assert.strictEqual(m.psUnmatched(12), "12 older box conversations are not listed: CuliBox cannot tell their project.");
  assert.strictEqual(m.psUnmatched(1), "1 older box conversation is not listed: CuliBox cannot tell its project.");
  for (const n of [0, -1, "3", undefined]) assert.strictEqual(m.psUnmatched(n), "");
});

test("an open row's lines: only what is known, with the permission mode's name", () => {
  const f = m.psFacts({ model: "claude-x", permission: "bypassPermissions", account: "default", branch: "", started: "0001-01-01T00:00:00Z" }, { last_activity: "" });
  assert.deepStrictEqual(f, [["Model", "claude-x"], ["Permissions", "Bypass"], ["Account", "default"]]);
  assert.deepStrictEqual(m.psFacts({ started: iso(at(2026, 5, 1, 9, 0)) }, { last_activity: iso(at(2026, 5, 2, 9, 0)) }).map((x) => x[0]), ["Started", "Last activity"]);
});

test("a refusal: go to the open session, New session where it has a step, else the sentence stays on the row", () => {
  const e = (status, code, more) => Object.assign(new Error("x"), { status, code, body: Object.assign({ error: "the reason", code }, more) });
  assert.deepStrictEqual(m.psRefusal(e(409, "conversation_open", { session_id: "s2" })), { act: "open", text: "The reason", session: "s2" });
  assert.strictEqual(m.psRefusal(e(409, "conversation_open")).act, "say", "open in a terminal: there is no session to go to");
  assert.deepStrictEqual(m.psRefusal(e(409, "agent_left", { session_id: "s2" })), { act: "say", text: "The reason", session: "s2" }, "its pane is dead: the sentence says what to do");
  assert.deepStrictEqual(m.psRefusal(e(409, "agent_left")), { act: "say", text: "The reason", session: "" });
  for (const c of ["needs_form", "store_locked", "store_unavailable", "account_no_token", "not_shared"]) assert.strictEqual(m.psRefusal(e(400, c)).act, "form", c);
  assert.strictEqual(m.psRefusal(e(400, "box_unavailable", { next: { kind: "setup" } })).act, "form");
  assert.strictEqual(m.psRefusal(e(400, "spawn_failed", { next: { kind: "report" } })).act, "say", "a bug report is no step");
  for (const c of ["conversation_busy", "resume_gone", "vm_restarting", ""]) assert.deepStrictEqual(m.psRefusal(e(409, c)), { act: "say", text: "The reason", session: "" });
  for (const x of [new TypeError("Failed to fetch"), Object.assign(new Error("Not Found"), { status: 404, code: "", body: null }), undefined]) {
    assert.strictEqual(m.psRefusal(x).text, "This session could not be resumed. Try again.");
  }
});
