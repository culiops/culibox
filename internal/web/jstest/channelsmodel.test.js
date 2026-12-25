"use strict";
// Settings > Telegram, the pure half (channelsmodel.js): what the page shows for one answer of GET /api/channels.
const test = require("node:test");
const assert = require("node:assert");
const m = require("../static/channelsmodel.js");

const view = (over, chan) => Object.assign({
  channels: [Object.assign({ name: "telegram", title: "Telegram", state: "off", levels: {}, switches: {}, stats: { sent: 0, answered: 0, refused: 0 } }, chan)],
  projects: [], away_minutes: 10, store_ready: true, store_locked: false, store_locks: true,
}, over);

test("the page's mode: the store first while there is no bot, then the channel's own state", () => {
  const mode = (over, chan) => m.chanModel(view(over, chan)).mode;
  assert.strictEqual(mode({ store_ready: false }), "nostore");
  assert.strictEqual(mode({ store_locked: true }), "locked");
  assert.strictEqual(mode({}), "connect");
  for (const s of ["store", "unpaired", "on", "paused"]) assert.strictEqual(mode({ store_locked: true }, { state: s }), s, s);
  assert.strictEqual(mode({}, { state: "something new" }), "connect");
});

test("an answer with nothing in it, or with null lists as Go writes them, is a page and not an error", () => {
  for (const v of [null, undefined, {}, [], "x", { channels: null, projects: null }]) assert.strictEqual(m.chanModel(v).projects.length, 0);
  const x = m.chanModel(view({ projects: [{ name: "a", known: true, apps: null }, null, { known: true }] }, { levels: null, switches: null, person: null, bot: null, stats: null }));
  assert.deepStrictEqual(x.projects, [{ name: "a", known: true, mayHost: false, level: "off", lowered: "", apps: [] }]);
  assert.strictEqual(x.away, 10);
  assert.strictEqual(m.chanIsView({ channels: null }), false);
  assert.strictEqual(m.chanIsView(view()), true);
});

test("a level or a switch the page does not know is off, a project of another agent has none, and an inherited name is no level", () => {
  const x = m.chanModel(view({ projects: [
    { name: "web", known: true, may_host: true, apps: [{ name: "cost", title: "Cost report" }, { name: "iam", title: "" }] },
    { name: "old", known: true }, { name: "other", known: false }, { name: "constructor", known: true },
  ] }, { state: "on", levels: { web: "answer", old: "everything", other: "read" }, switches: { web: { cost: true, iam: "yes" } } }));
  assert.deepStrictEqual(x.projects.map((p) => p.level), ["answer", "off", "off", "off"]);
  assert.deepStrictEqual(x.projects[0].apps, [{ name: "cost", title: "Cost report", on: true }, { name: "iam", title: "iam", on: false }]);
});

test("a project that shares a box with one of a lower level says which, in the words of that one's list", () => {
  const low = (lowered, levels) => m.chanModel(view({ projects: [{ name: "web", known: true }, { name: "ops", known: true }] }, { state: "on", levels, lowered })).projects.map((p) => p.lowered);
  assert.deepStrictEqual(low({ web: "ops" }, { web: "answer", ops: "name" }), ["Shares a box with ops, so the lower level counts: Name only.", ""]);
  assert.deepStrictEqual(low({ web: "ops" }, { web: "answer" }), ["Shares a box with ops, so the lower level counts: Off.", ""], "a level that is missing is Off");
  assert.deepStrictEqual(low({ web: "gone" }, { web: "read" }), ["Shares a box with gone, so the lower level counts: Off.", ""], "nor is one of a project that is no more");
  for (const none of [undefined, null, {}, [], "x", { web: "" }, { web: null }, { web: 7 }, { other: "ops" }]) assert.deepStrictEqual(low(none, { web: "answer" }), ["", ""]);
});

test("who is connected: the name in one clean line, else the account's number", () => {
  const who = (person) => m.chanStatus(m.chanModel(view({}, { state: "on", person }))).text;
  assert.strictEqual(who({ id: "42", name: "Ada  Lovelace" }), "Connected to Ada Lovelace");
  assert.strictEqual(who({ id: "42", name: "" }), "Connected to account 42");
  assert.strictEqual(who({ id: "42", name: "A‮da\n\u0007" }), "Connected to A da");
  assert.strictEqual([...m.chanName("x".repeat(200))].length, 64);
});

test("only an https address of the server's becomes a link", () => {
  assert.strictEqual(m.chanHTTPS("https://t.me/x_bot"), "https://t.me/x_bot");
  for (const bad of ["javascript:alert(1)", "http://t.me/x", "https://a b", " https://t.me/x", "", null, 7]) assert.strictEqual(m.chanHTTPS(bad), "", String(bad));
});

test("Set all sends the projects that change, only those that can have a level", () => {
  const ps = [{ name: "a", known: true, level: "off" }, { name: "b", known: true, level: "read" }, { name: "c", known: false, level: "off" }];
  assert.deepStrictEqual(m.chanSetAll(ps, "read"), { a: "read" });
  assert.deepStrictEqual(m.chanSetAll(ps, "answer"), { a: "answer", b: "answer" });
  assert.strictEqual(m.chanSetAll(ps.slice(1), "read"), null);
  assert.strictEqual(m.chanSetAll(ps, ""), null);
  assert.strictEqual(m.chanSetAll(ps, "all"), null);
});

test("the table is the same table while only levels and ticks change", () => {
  const ps = (level, on) => [{ name: "a", known: true, level, apps: [{ name: "x", title: "X", on }] }];
  assert.strictEqual(m.chanShape(ps("off", false)), m.chanShape(ps("read", true)));
  assert.notStrictEqual(m.chanShape(ps("off", false)), m.chanShape([{ name: "a", known: true, level: "off", apps: [] }]));
});

test("the address: one that only means this machine is no use on a phone", () => {
  for (const a of ["http://localhost:8899", "http://127.0.0.1:9000", "http://[::1]:80", "https://x.localhost", "http://0.0.0.0"]) {
    assert.strictEqual(m.chanOnlyHere(a), true, a);
    assert.match(m.chanAddressNote(a), /^A phone cannot open this address/);
  }
  for (const a of ["https://culibox.example", "https://localhost.example", "http://box:9000"]) assert.strictEqual(m.chanAddressNote(a), "", a);
  assert.match(m.chanAddressNote(""), /^Not set/);
});

test("away: the usual choices, and the one that is set when it is another", () => {
  assert.deepStrictEqual(m.chanAwayOptions(10).map((o) => o.label), ["1 minute", "5 minutes", "10 minutes", "15 minutes", "30 minutes", "1 hour", "2 hours", "4 hours"]);
  assert.ok(m.chanAwayOptions(7).some((o) => o.value === 7 && o.label === "7 minutes"));
  assert.deepStrictEqual(m.chanAwayOptions(90).map((o) => o.value), [1, 5, 10, 15, 30, 60, 90, 120, 240]);
});

test("the code: ten minutes at most whatever the two clocks say, and counted down to nothing", () => {
  const now = Date.parse("2026-12-25T10:00:00Z");
  const code = (expires) => m.chanCode({ link: "https://t.me/x_bot?start=abc", expires, qr: null }, now);
  assert.strictEqual(m.chanLeft(code("2026-12-25T10:04:30Z"), now), 270);
  assert.strictEqual(m.chanLeft(code("2026-12-25T18:00:00Z"), now), 600);
  assert.strictEqual(m.chanLeft(code("not a time"), now), 600);
  assert.strictEqual(m.chanLeft(code("2026-12-25T09:00:00Z"), now), 0);
  assert.strictEqual(m.chanCountdown(270), "This code works for 4:30 more");
  assert.strictEqual(m.chanCountdown(5), "This code works for 0:05 more");
  for (const bad of [null, {}, { link: "javascript:1" }]) assert.strictEqual(m.chanCode(bad, now), null);
});

// The path is read back into modules and compared with the rows, quiet zone included.
test("the QR path is the rows, module for module, with four white modules around them", () => {
  const n = 25;
  let seed = 7;
  const rows = Array.from({ length: n }, () => Array.from({ length: n }, () => ((seed = (seed * 1103515245 + 12345) % 2147483648) > 1073741824 ? "1" : "0")).join(""));
  const q = m.chanQR(rows);
  assert.strictEqual(q.size, n + 8);
  const seen = Array.from({ length: q.size }, () => Array(q.size).fill("0"));
  for (const [, x, y, w, back] of q.d.matchAll(/M(\d+) (\d+)h(\d+)v1h-(\d+)z/g)) {
    assert.strictEqual(w, back);
    for (let i = 0; i < Number(w); i++) seen[Number(y)][Number(x) + i] = "1";
  }
  assert.strictEqual(q.d.replace(/M\d+ \d+h\d+v1h-\d+z/g, ""), "", "nothing else is in the path");
  const white = "0".repeat(n + 8);
  const want = [white, white, white, white, ...rows.map((r) => "0000" + r + "0000"), white, white, white, white];
  assert.strictEqual(seen.map((r) => r.join("")).join("\n"), want.join("\n"));
});

test("rows that are no QR code draw nothing", () => {
  const ok = Array(21).fill("1".repeat(21));
  assert.ok(m.chanQR(ok));
  for (const bad of [null, [], "x", ok.slice(1), [...ok.slice(1), "1".repeat(20)], [...ok.slice(1), "2".repeat(21)], [...ok.slice(1), 7], Array(178).fill("1".repeat(178))]) {
    assert.strictEqual(m.chanQR(bad), null);
  }
});

test("what went wrong says what to do; an unknown refusal is the server's sentence, no answer is no blame", () => {
  const e = (o) => m.chanErrText(o);
  assert.match(e({ status: 400, code: "bad_token" }), /Copy the whole line/);
  assert.match(e({ status: 400, code: "token_refused" }), /Copy it again/);
  assert.match(e({ status: 502, code: "unreachable" }), /cannot be reached from this machine/);
  assert.strictEqual(e({ status: 409, code: "x", message: "A sentence." }), "A sentence.");
  assert.strictEqual(e({ status: 401, message: "unauthorized" }), "You are signed out. Sign in again.");
  assert.match(e({ timedOut: true }), /did not answer/);
  assert.match(e(new TypeError("Failed to fetch")), /^CuliBox cannot be reached/);
});

test("four weeks in one line, and nothing before the first message", () => {
  assert.strictEqual(m.chanStatsLine({ sent: 0, answered: 0, refused: 0 }), "");
  assert.strictEqual(m.chanStatsLine({ sent: 12, answered: 5, refused: 0 }), "Last 28 days: 12 sent, 5 answered.");
  assert.strictEqual(m.chanStatsLine({ sent: 12, answered: 5, refused: 1 }), "Last 28 days: 12 sent, 5 answered, 1 answer not taken.");
});
