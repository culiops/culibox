"use strict";
// The rules behind a row of another CuliBox in the sidebar (serversmodel.js): the link, the answer, the counts and the words.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { srvCleanURL, srvParseLink, srvMakeLink, srvCleanStatus, srvCountAgents, srvMixed, srvStep, srvRowText, srvIsAddress, srvSignIn } = require("../static/serversmodel.js");

// Made here, so that no literal looks like a key.
const KEY = "cbs_" + "aB3d".repeat(7);
const MIN = 60e3, HOUR = 60 * MIN, DAY = 24 * HOUR;
const T0 = 1_800_000_000_000;

test("srvCountAgents counts as the server does (the shared table)", () => {
  const cases = JSON.parse(fs.readFileSync(path.join(__dirname, "../testdata/server-counts.json"), "utf8"));
  assert.ok(cases.length >= 10);
  for (const c of cases) assert.deepStrictEqual(srvCountAgents(c.sessions), c.want, c.name);
  for (const junk of [null, undefined, {}, [null, 1, "x"]]) assert.deepStrictEqual(srvCountAgents(junk), { working: 0, waiting: 0, finished: 0 });
});

test("srvParseLink reads a link and gives the address the way the list keeps it", () => {
  for (const [text, url] of [
    [`https://prd.example.com/#server=${KEY}`, "https://prd.example.com"],
    [`  https://PRD.example.com:9443/#server=${KEY}\n`, "https://prd.example.com:9443"],
    [`https://a.example.com:443#server=${KEY}`, "https://a.example.com"],
    [`http://localhost:18902/#server=${KEY}`, "http://localhost:18902"],
    [`http://127.0.0.1:18902/#server=${KEY}`, "http://127.0.0.1:18902"],
    [`http://100.64.0.7:9000/#server=${KEY}`, "http://100.64.0.7:9000"],
    [`http://[::1]:8899/#server=${KEY}`, "http://[::1]:8899"],
    [`http://[fd7a::1]:9000/#server=${KEY}`, "http://[fd7a::1]:9000"],
  ]) assert.deepStrictEqual(srvParseLink(text), { url, key: KEY, code: "" }, text);
});

test("srvParseLink takes nothing else", () => {
  for (const text of ["", null, undefined, 7, "hello", KEY, "https://prd.example.com", "https://prd.example.com/", "https://prd.example.com/#server=",
    `https://prd.example.com/#server=${KEY}x`, `https://prd.example.com/#server=${KEY.slice(0, -1)}`, `https://prd.example.com/#server=abx_${KEY.slice(4)}`,
    `https://prd.example.com/#other=${KEY}`, `https://prd.example.com/x#server=${KEY}`, `https://prd.example.com//#server=${KEY}`,
    `https://prd.example.com/?a=1#server=${KEY}`, `https://prd.example.com?#server=${KEY}`, `https://u:p@prd.example.com/#server=${KEY}`,
    `https://@prd.example.com/#server=${KEY}`, `http://example.com/#server=${KEY}`, `http://8.8.8.8/#server=${KEY}`, `http://100.128.0.1/#server=${KEY}`,
    `http://0.0.0.0:8899/#server=${KEY}`, `http://localhost.example.com/#server=${KEY}`, `javascript:alert(1)#server=${KEY}`, `javascript://x/#server=${KEY}`,
    `//prd.example.com/#server=${KEY}`, `https:prd.example.com/#server=${KEY}`, `https://prd.example.com:0/#server=${KEY}`, `https://prd.example.com./#server=${KEY}`,
    `https://prd.example.com\\@evil/#server=${KEY}`, `https://prd.exa mple.com/#server=${KEY}`, `https://prd.example.com/#server=${KEY}#server=${KEY}`])
    assert.strictEqual(srvParseLink(text), null, String(text));
});

test("srvIsAddress: a machine's address where its link belongs", () => {
  for (const text of ["http://pc:9000", " https://prd.example.com ", "https://prd.example.com:9443/", "http://pc:9000/#session=1", "pc:9000", "prd.example.com:9443/", "100.64.0.7:9000", "HTTP://PC"])
    assert.strictEqual(srvIsAddress(text), true, text);
  for (const text of ["", null, 7, "hello", "pc", KEY, "#server=" + KEY, `https://prd.example.com/#server=${KEY.slice(0, -1)}`, `http://pc:9000/#server=${KEY}`, "javascript:alert(1)", "two words:80"])
    assert.strictEqual(srvIsAddress(text), false, String(text));
});

const CODE = "cbl_" + "AB3D".repeat(6) + "XY";

test("a link with a one-time sign-in code: read, made, and never half read", () => {
  const url = "https://pc.example.com";
  const link = srvMakeLink(url, KEY, CODE);
  assert.strictEqual(link, `${url}/#server=${KEY}&login=${CODE}`);
  assert.deepStrictEqual(srvParseLink(link), { url, key: KEY, code: CODE });
  for (const tail of ["&login=", "&login=cbl_", "&login=" + CODE + "&x=1", "&login=" + KEY, "&login=" + CODE + "%20", "&Login=" + CODE, "&login=" + CODE + "/../x", "&"])
    assert.strictEqual(srvParseLink(`${url}/#server=${KEY}${tail}`), null, tail);
  assert.strictEqual(srvMakeLink(url, KEY, "nope"), null);
});

test("srvSignIn: the login page with the code behind the #, or the machine's own page", () => {
  assert.strictEqual(srvSignIn("https://pc.example.com", CODE), "https://pc.example.com/login#token=" + CODE);
  assert.strictEqual(srvSignIn("https://pc.example.com", ""), "https://pc.example.com/");
});

test("srvMakeLink and srvParseLink are each other's reverse", () => {
  for (const a of ["https://prd.example.com", "https://prd.example.com:9443", "http://localhost:18902", "http://100.64.0.7:9000"]) {
    const link = srvMakeLink(a, KEY);
    assert.strictEqual(link, `${a}/#server=${KEY}`);
    assert.deepStrictEqual(srvParseLink(link), { url: a, key: KEY, code: "" });
  }
  assert.strictEqual(srvMakeLink(" https://PC.example.com/ ", KEY), `https://pc.example.com/#server=${KEY}`);
  for (const bad of ["", null, "pc.example.com", "http://pc.example.com", "https://pc.example.com/x", "javascript:alert(1)"])
    assert.strictEqual(srvMakeLink(bad, KEY), null, String(bad));
  assert.strictEqual(srvMakeLink("https://pc.example.com", "nope"), null);
});

test("srvCleanStatus trusts nothing in the answer", () => {
  const good = { v: 1, name: "prd-3", color: "#B45309", working: 3, waiting: 1, finished: 0 };
  assert.deepStrictEqual(srvCleanStatus(good), { name: "prd-3", color: "#B45309", working: 3, waiting: 1, finished: 0 });
  // A later version adds fields; this page still reads the ones it knows.
  assert.deepStrictEqual(srvCleanStatus({ ...good, v: 2, sessions: ["x"] }), srvCleanStatus(good));
  assert.strictEqual(srvCleanStatus({ ...good, name: "x".repeat(5000) }).name, "x".repeat(40));
  assert.strictEqual(srvCleanStatus({ ...good, name: " a\u0000b\n\u202Ec\u200b " }).name, "abc");
  assert.strictEqual([...srvCleanStatus({ ...good, name: "\u{1F600}".repeat(60) }).name].length, 40);
  for (const name of [7, null, {}, undefined]) assert.strictEqual(srvCleanStatus({ ...good, name }).name, "");
  for (const color of ["red;x", "red", "#b45", "#b45309;", "#b45309\n", 7, null]) assert.strictEqual(srvCleanStatus({ ...good, color }).color, "", String(color));
  for (const [n, want] of [[-1, 0], [1.5, 0], ["3", 0], [NaN, 0], [null, 0], [undefined, 0], [1e9, 999], [999, 999], [0, 0]])
    assert.strictEqual(srvCleanStatus({ ...good, working: n }).working, want, String(n));
  for (const junk of [null, undefined, [], [good], "x", 7, {}, { ...good, v: 0 }, { ...good, v: "1" }]) assert.strictEqual(srvCleanStatus(junk), null, JSON.stringify(junk));
});

test("srvMixed: only an https page and an http address that is not this device", () => {
  assert.strictEqual(srvMixed("https:", "http://100.64.0.7:9000"), true);
  assert.strictEqual(srvMixed("https:", "https://prd.example.com"), false);
  assert.strictEqual(srvMixed("http:", "http://100.64.0.7:9000"), false);
  for (const u of ["http://localhost:8899", "http://127.0.0.1:8899", "http://[::1]:8899"]) assert.strictEqual(srvMixed("https:", u), false, u);
});

const st = (o) => ({ name: "b", color: "", working: 0, waiting: 0, finished: 0, ...o });
const good = (o, at = T0) => srvStep(null, { ok: true, status: st(o) }, at);
const miss = { ok: false, code: 0 };

test("the row says the first that applies", () => {
  const says = (state, now, text, amber, off, kind) => assert.deepStrictEqual(srvRowText(state, now), { text, kind, amber, off }, text);
  says(null, T0, "", false, false, "");
  says(good({ working: 3, waiting: 1, finished: 2 }), T0, "1 waiting for you", true, false, "waiting");
  says(good({ working: 3, finished: 2 }), T0, "3 working", false, false, "working");
  says(good({ finished: 2 }), T0, "2 finished", false, false, "ok");
  says(good({}), T0, "nothing running", false, false, "ok");
  says({ ...good({ waiting: 1 }), mixed: true }, T0, "state needs https", false, true, "locked");
  let s = srvStep(good({ waiting: 1 }), miss, T0 + 10e3);
  s = srvStep(s, miss, T0 + 20e3);
  says(s, T0 + 20e3, "no answer", false, true, "off");
  says({ ...s, mixed: true }, T0 + 20e3, "state needs https", false, true, "locked");
  says(s, T0 + MIN, "no answer for 1m", false, true, "off");
  says(s, T0 + 5 * MIN + 59e3, "no answer for 5m", false, true, "off");
  says(s, T0 + 3 * HOUR + MIN, "no answer for 3h", false, true, "off");
  says(s, T0 + 2 * DAY + HOUR, "no answer for 2d", false, true, "off");
  s = srvStep(s, { ok: false, code: 401 }, T0 + 30e3);
  says({ ...s, mixed: true }, T0 + HOUR, "link removed", false, true, "gone");
});

test("a server that never answered has no age", () => {
  let s = srvStep(null, miss, T0);
  assert.deepStrictEqual(srvRowText(s, T0), { text: "", kind: "", amber: false, off: false }); // one miss says nothing yet
  s = srvStep(s, miss, T0 + 10e3);
  assert.strictEqual(srvRowText(s, T0 + HOUR).text, "no answer");
});

test("one miss keeps the row; a good answer brings it back", () => {
  let s = srvStep(good({ working: 3 }), miss, T0 + 10e3);
  assert.strictEqual(srvRowText(s, T0 + 10e3).text, "3 working");
  s = srvStep(s, { ok: false, code: 502 }, T0 + 20e3);
  assert.strictEqual(srvRowText(s, T0 + 2 * MIN).text, "no answer for 2m");
  s = srvStep(s, { ok: true, status: st({ working: 1 }) }, T0 + 8 * HOUR);
  assert.deepStrictEqual(srvRowText(s, T0 + 8 * HOUR), { text: "1 working", kind: "working", amber: false, off: false });
  assert.strictEqual(srvRowText(srvStep(s, miss, T0 + 9 * HOUR), T0 + 9 * HOUR).text, "1 working"); // the misses count from zero again
  // An answer that is not one of a CuliBox is a miss.
  assert.strictEqual(srvStep(s, { ok: true, status: null }, T0).misses, 1);
});

test("only the assigned private IPv6 ranges are near: fc00::/7 and fe80::/10, as in Go", () => {
  for (const ok of ["fc00::1", "fd7a::1", "fe80::1", "febf::1"]) assert.ok(srvCleanURL("http://[" + ok + "]:9000"), ok);
  for (const bad of ["fd:a::1", "fe8::1", "fec0::1", "fc::1"]) assert.strictEqual(srvCleanURL("http://[" + bad + "]:9000"), null, bad);
});
