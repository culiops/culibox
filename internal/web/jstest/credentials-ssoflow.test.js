"use strict";
// The AWS sign-in panel, its start and its poll (credentials.js), lifted out of the Credentials edit dialog so the
// New session dialog and the Credentials table can draw and run the same flow. credentials.js and elevation.js run
// in one vm context over fakedom.js, with a scripted `api`, a fake setInterval/clearInterval and a Date.now the test moves.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const URI_OK = "https://device.sso.us-east-1.amazonaws.com/?user_code=ABCD-EFGH";
const GONE_404 = "No sign-in is in progress any more. Press Sign in to start another.";
const WARN = "That address is not on AWS's usual sign-in domains. Check it before you sign in.";

// What the context made has the context's Object.prototype: compare it as plain JSON.
const plain = (v) => JSON.parse(JSON.stringify(v === undefined ? null : v));

// fakedom's Node has no lastChild, which awsLine reads.
class TNode extends Node { get lastChild() { return this.children[this.children.length - 1] || null; } }

function page() {
  const doc = { activeElement: null };
  doc.createElement = (t) => new TNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.getElementById = () => null;
  doc.addEventListener = () => {};
  const timers = new Map();
  let seq = 0;
  const box = {
    document: doc, console, Promise, JSON, Map, Set, Math, URL, encodeURIComponent,
    now: 1000000, calls: [], answers: [], cleared: [], timers, repaints: [], found: [], checked: [],
    setInterval: (fn) => { timers.set(++seq, fn); return seq; },
    clearInterval: (id) => { box.cleared.push(id); timers.delete(id); },
    // answers: a queue of values (resolve) or { reject: e } for the next api call; a function is called to make the promise.
    api: (p, opt) => {
      box.calls.push({ path: p, method: (opt && opt.method) || "GET", body: opt && opt.body ? JSON.parse(opt.body) : undefined });
      const a = box.answers.shift();
      if (typeof a === "function") return a();
      if (a && a.reject) return Promise.reject(a.reject);
      return Promise.resolve(a);
    },
  };
  box.Date = class extends Date { static now() { return box.now; } };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["elevation.js", "credentials.js"]) {
    new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  }
  // The rest of the Credentials view is out of this test's reach: record what it is asked.
  box.awsPaintRes = (r) => { box.repaints.push(r); };
  box.awsFindRoles = (r) => { box.found.push(r); };
  box.awsCheckRow = (r) => { box.checked.push(r); };
  const ev = (src) => vm.runInContext(src, ctx);
  const row = { source_profile: "corp", err: "", busy: "", signIn: "" };
  box.theRow = row;
  ev("awsFlow = { mode: 'edit', rows: [theRow], profiles: [], selected: new Set(), sso: {}, timers: new Set(), saving: false, msg: '', loadErr: '' }");
  const tick = (id) => box.timers.get(id === undefined ? [...box.timers.keys()][0] : id)();
  return { box, ev, row, tick, flow: () => plain(ev("awsFlow.sso")), timersLeft: () => ev("awsFlow.timers.size") };
}

const all = (n, sel) => n.querySelectorAll(sel);
const btn = (n, label) => all(n, "button").find((b) => b.textContent === label);
const waiting = (uri, over) => ({ state: "waiting", code: "ABCD-EFGH", uri, uri_trusted: true, ...over });
const SO = (p, state) => { p.box.theState = state; p.ev("awsFlow.sso.corp = theState"); };

test("awsSSOStart: a 502 with a command shows the host command; a 400 is the row's error", async () => {
  const p = page();
  p.box.answers.push({ reject: { status: 502, body: { command: "aws sso login --profile corp" } } });
  await p.box.awsSSOStart(p.row);
  assert.deepStrictEqual(p.box.calls[0], { path: "/api/credentials/aws/sso-login", method: "POST", body: { source_profile: "corp" } });
  assert.deepStrictEqual(p.flow().corp, { state: "cmd", command: "aws sso login --profile corp" });
  assert.strictEqual(p.row.err, "");
  assert.strictEqual(p.box.timers.size, 0, "a host command starts no poll");

  const q = page();
  const bad = { status: 400, message: "bad" };
  q.box.answers.push({ reject: bad });
  await q.box.awsSSOStart(q.row);
  assert.strictEqual(q.flow().corp, undefined);
  assert.strictEqual(q.row.err, q.box.awsErrText(bad));
  assert.notStrictEqual(q.row.err, "");
});

test("awsSSOPoll: waiting, then ok, stops the timer and picks up the interrupted role search", async () => {
  const p = page();
  p.row.signIn = "roles";
  p.box.answers.push({ state: "waiting", code: "ABCD-EFGH", uri: URI_OK, uri_trusted: true });
  await p.box.awsSSOStart(p.row);
  assert.strictEqual(p.flow().corp.st.state, "waiting");
  assert.strictEqual(p.timersLeft(), 1);
  p.box.answers.push({ state: "ok" });
  await p.tick();
  assert.strictEqual(p.flow().corp.st.state, "ok");
  assert.strictEqual(p.timersLeft(), 0);
  assert.strictEqual(p.box.timers.size, 0, "the interval is cleared");
  assert.strictEqual(p.box.calls[1].path, "/api/credentials/aws/sso-login?profile=corp");
  assert.deepStrictEqual(p.box.found, [p.row], "awsFindRoles is called once with the row");
  assert.strictEqual(p.row.signIn, "");
});

test("awsSSOPoll: a 404 is 'No sign-in is in progress any more…'; the time limit is awsSSOTimedOut()", async () => {
  const p = page();
  p.box.answers.push({ state: "waiting", code: "A", uri: URI_OK, uri_trusted: true });
  await p.box.awsSSOStart(p.row);
  p.box.answers.push({ reject: { status: 404 } });
  await p.tick();
  assert.deepStrictEqual(p.flow().corp, { state: "gone", msg: GONE_404 });
  assert.strictEqual(p.timersLeft(), 0);

  const q = page();
  q.box.answers.push({ state: "waiting", code: "A", uri: URI_OK, uri_trusted: true });
  await q.box.awsSSOStart(q.row);
  const max = q.ev("AWS_SSO_POLL_MAX");
  const before = q.box.calls.length;
  q.box.now += max + 1;
  await q.tick();
  assert.deepStrictEqual(q.flow().corp, plain(q.box.awsSSOTimedOut()));
  assert.strictEqual(q.box.calls.length, before, "no GET is made on the tick that gives up");
  assert.strictEqual(q.timersLeft(), 0);
});

test("awsSignInNode: a trusted https AWS address is a link; any other is shown as text with the warning", () => {
  const p = page();
  SO(p, { st: waiting(URI_OK) });
  const good = p.box.awsSignInNode(p.row);
  const links = all(good, "a");
  assert.strictEqual(links.length, 1);
  assert.strictEqual(links[0].href, URI_OK);
  assert.strictEqual(links[0].target, "_blank");
  assert.strictEqual(links[0].rel, "noopener noreferrer");
  assert.strictEqual(links[0].textContent, URI_OK);
  assert.strictEqual(all(good, "div.ssocode")[0].textContent, "ABCD-EFGH");
  assert.ok(!btn(good, "Copy address"), "a trusted address is the link, no Copy");

  for (const [uri, trusted] of [["https://evil.example/x", true], [URI_OK, false]]) {
    SO(p, { st: waiting(uri, { uri_trusted: trusted }) });
    const bad = p.box.awsSignInNode(p.row);
    assert.strictEqual(all(bad, "a").length, 0, "no link for " + uri + " trusted=" + trusted);
    assert.strictEqual(all(bad, "code.cmd")[0].textContent, uri);
    assert.ok(all(bad, "p.hint").some((h) => h.textContent === WARN));
    // The address is long: one click copies it (it never becomes a link).
    const copied = [];
    p.box.copyText = (t, done) => { copied.push(t); done(true); };
    p.box.setTimeout = () => 0;
    const cp = btn(bad, "Copy address");
    assert.ok(cp, "Copy address for " + uri);
    cp.onclick();
    assert.deepStrictEqual(copied, [uri]);
    assert.strictEqual(cp.textContent, "Copied");
  }
});

test("ssoSourceWatch: the same answers through hooks, and a poll in flight after stop never calls back", async () => {
  const p = page();
  const seen = { state: [], end: [], stop: [] };
  let live = true;
  const hooks = { alive: () => live, onState: (v) => seen.state.push(plain(v)), onEnd: (s) => seen.end.push(s), onStop: (id) => seen.stop.push(id) };
  p.box.answers.push({ state: "waiting", code: "A" }, { state: "failed" });
  const id = p.box.ssoSourceWatch("corp", hooks);
  assert.strictEqual(typeof id, "number");
  await p.tick(id);
  await p.tick(id);
  assert.deepStrictEqual(seen.state, [{ st: { state: "waiting", code: "A" } }, { st: { state: "failed" } }]);
  assert.deepStrictEqual(seen.end, ["failed"]);
  assert.deepStrictEqual(seen.stop, [id]);
  assert.deepStrictEqual(p.box.cleared, [id]);
  assert.deepStrictEqual(p.box.calls.map((c) => c.path), ["/api/credentials/aws/sso-login?profile=corp", "/api/credentials/aws/sso-login?profile=corp"]);

  // alive() turns false while a GET is pending: its answer is dropped.
  const q = page();
  const s2 = { state: [], end: [], stop: [] };
  let alive = true, release;
  const h2 = { alive: () => alive, onState: (v) => s2.state.push(v), onEnd: (x) => s2.end.push(x), onStop: (i) => s2.stop.push(i) };
  q.box.answers.push(() => new Promise((r) => { release = () => r({ state: "waiting" }); }));
  const id2 = q.box.ssoSourceWatch("corp", h2);
  const pending = q.tick(id2);
  alive = false;
  release();
  await pending;
  assert.deepStrictEqual(s2.state, []);
  assert.deepStrictEqual(s2.end, []);
  // The next tick sees it is not alive and stops, with no answer and no end.
  await q.tick(id2);
  assert.deepStrictEqual([s2.state, s2.end, s2.stop], [[], [], [id2]]);
  assert.strictEqual(q.box.calls.length, 1, "no further GET once it is not alive");

  // A tick that stops the watch makes an earlier tick's late answer silent.
  const r = page();
  const s3 = { state: [], end: [], stop: [] };
  let late;
  const h3 = { alive: () => true, onState: (v) => s3.state.push(plain(v)), onEnd: (x) => s3.end.push(x), onStop: (i) => s3.stop.push(i) };
  r.box.answers.push(() => new Promise((res) => { late = () => res({ state: "waiting" }); }), { state: "ok" });
  const id3 = r.box.ssoSourceWatch("corp", h3);
  const first = r.tick(id3);
  await r.tick(id3);
  assert.deepStrictEqual(s3.end, ["ok"]);
  late();
  await first;
  assert.deepStrictEqual(s3.state, [{ st: { state: "ok" } }], "the late waiting answer is never reported");
  assert.deepStrictEqual(s3.end, ["ok"]);
});

test("ssoSourceWatch: the time limit, a 404 and another error end it with a gone state", async () => {
  const p = page();
  const states = [], stops = [];
  const hooks = { alive: () => true, onState: (v) => states.push(plain(v)), onEnd: () => states.push("END"), onStop: (i) => stops.push(i) };
  const id = p.box.ssoSourceWatch("corp", hooks);
  p.box.now += p.ev("AWS_SSO_POLL_MAX") + 1;
  await p.tick(id);
  assert.deepStrictEqual(states, [plain(p.box.awsSSOTimedOut())]);
  assert.deepStrictEqual(stops, [id]);
  assert.strictEqual(p.box.calls.length, 0);

  const q = page();
  const st2 = [];
  const id2 = q.box.ssoSourceWatch("corp", { alive: () => true, onState: (v) => st2.push(plain(v)), onEnd: () => st2.push("END"), onStop: () => {} });
  const boom = { status: 500, message: "boom" };
  q.box.answers.push({ reject: { status: 404 } });
  await q.tick(id2);
  assert.deepStrictEqual(st2, [{ state: "gone", msg: GONE_404 }]);
  const id3 = q.box.ssoSourceWatch("corp", { alive: () => true, onState: (v) => st2.push(plain(v)), onEnd: () => st2.push("END"), onStop: () => {} });
  q.box.answers.push({ reject: boom });
  await q.tick(id3);
  assert.deepStrictEqual(st2[1], { state: "gone", msg: q.box.awsErrText(boom) });
  assert.strictEqual(st2.length, 2, "no onEnd for a gone state");
});

test("ssoSourceStart: a start, a host command, and any other failure", async () => {
  const p = page();
  p.box.answers.push({ state: "waiting", code: "A" });
  assert.deepStrictEqual(plain(await p.box.ssoSourceStart("corp")), { st: { state: "waiting", code: "A" } });
  assert.deepStrictEqual(p.box.calls[0], { path: "/api/credentials/aws/sso-login", method: "POST", body: { source_profile: "corp" } });
  p.box.answers.push({ reject: { status: 502, body: { command: "aws sso login --profile corp" } } });
  assert.deepStrictEqual(plain(await p.box.ssoSourceStart("corp")), { state: "cmd", command: "aws sso login --profile corp" });
  p.box.answers.push({ reject: { status: 500, body: { command: "aws sso login --profile corp" } } });
  assert.deepStrictEqual(plain(await p.box.ssoSourceStart("corp")), { state: "cmd", command: "aws sso login --profile corp" });
  const e502 = { status: 502, body: {} }, e400 = { status: 400, message: "bad" }, e500 = { status: 500, body: { command: 7 } };
  for (const e of [e502, e400, e500]) {
    p.box.answers.push({ reject: e });
    assert.strictEqual((await p.box.ssoSourceStart("corp")).error, e);
  }
});

test("awsSSOStartFailure: any status with a non-empty string command is the host command", () => {
  const { awsSSOStartFailure } = page().box;
  const cmd = "aws sso login --profile p";
  for (const status of [500, 502]) {
    assert.deepStrictEqual(plain(awsSSOStartFailure({ status, body: { command: cmd } })), { state: "cmd", command: cmd });
  }
  for (const e of [{ status: 400, body: { error: "x" } }, { status: 500, body: { command: 7 } }, { status: 500, body: { command: "" } }, { status: 500 }, null]) {
    assert.strictEqual(awsSSOStartFailure(e), null);
  }
});

test("ssoPanelNodes: the panel awsSignInNode draws, for each state", () => {
  const p = page();
  const { ssoPanelNodes, ssoFlowNodes } = p.box;
  let started = 0;
  const go = () => { started++; };

  const idle = ssoPanelNodes(undefined, "corp", go, false);
  assert.strictEqual(idle.tag, "div");
  assert.strictEqual(idle.className, "ssopanel");
  assert.strictEqual(all(idle, "span").find((s) => s.className.includes("bdg")).textContent, "SSO expired");
  assert.ok(all(idle, "span").some((s) => s.textContent === "Sign in again on this host."));
  const signIn = btn(idle, "Sign in");
  assert.strictEqual(signIn.disabled, false);
  signIn.onclick();
  assert.strictEqual(started, 1);
  assert.strictEqual(btn(ssoPanelNodes(undefined, "corp", go, true), "Sign in").disabled, true, "disabled while busy");
  assert.strictEqual(all(idle, "p.hint").length, 0);

  const gone = ssoPanelNodes({ state: "gone", msg: "m" }, "corp", go, false);
  assert.ok(btn(gone, "Sign in"));
  assert.strictEqual(all(gone, "p.hint")[0].textContent, "m");

  const cmd = ssoPanelNodes({ state: "cmd", command: "c" }, "corp", go, false);
  assert.strictEqual(all(cmd, "p.hint")[0].textContent, "This page could not start the sign-in here. Run this on the host, then check again:");
  assert.strictEqual(all(cmd, "code.cmd")[0].textContent, "c");
  assert.strictEqual(all(cmd, "button").length, 0);

  const ok = ssoPanelNodes({ st: { state: "ok" } }, "corp", go, false);
  assert.ok(ok.textContent.includes("Signed in as corp."));
  assert.strictEqual(all(ok, "button").length, 0);

  const failed = ssoPanelNodes({ st: { state: "failed" } }, "corp", go, true);
  assert.ok(failed.textContent.includes("Sign-in failed"));
  btn(failed, "Try again").onclick();
  assert.strictEqual(started, 2, "Try again calls onStart");

  const wait = ssoPanelNodes({ st: waiting(URI_OK) }, "corp", go, false);
  assert.strictEqual(all(wait, "p.hint")[0].textContent, "Open this address in any browser, sign in, and enter the code:");
  assert.strictEqual(all(wait, "a")[0].href, URI_OK);
  assert.strictEqual(all(wait, "div.ssocode")[0].textContent, "ABCD-EFGH");
  assert.strictEqual(all(wait, "p.hint").pop().textContent, "Waiting for you to finish…");

  // ssoFlowNodes: the states of a sign-in that has started; nothing before one or after it is gone.
  const f = () => {};
  assert.ok(Array.isArray(ssoFlowNodes(undefined, "corp", f)));
  assert.strictEqual(ssoFlowNodes(undefined, "corp", f).length, 0);
  assert.strictEqual(ssoFlowNodes({ state: "gone" }, "corp", f).length, 0);
  const nodes = ssoFlowNodes({ st: waiting(URI_OK) }, "corp", f);
  assert.ok(nodes.length >= 3 && nodes.every((n) => n instanceof Node));
  let retried = 0;
  const [failedLine] = ssoFlowNodes({ st: { state: "failed" } }, "corp", () => { retried++; });
  btn(failedLine, "Try again").onclick();
  assert.strictEqual(retried, 1);
});

test("the sign-in text from the server reaches the DOM as text only", () => {
  const p = page();
  const evil = '<img src=x onerror=alert(1)>';
  const wait = p.box.ssoPanelNodes({ st: waiting("https://evil.example/" + evil, { code: evil }) }, "corp", () => {}, false);
  for (const n of all(wait, "*")) assert.notStrictEqual(n.tag, "img");
  assert.ok(wait.textContent.includes(evil));
  const cmd = p.box.ssoPanelNodes({ state: "cmd", command: evil }, "corp", () => {}, false);
  assert.strictEqual(all(cmd, "code.cmd")[0].textContent, evil);
});
