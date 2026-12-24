"use strict";
// #484: a session whose terminal the server lost while the agent runs. While the server tries by itself the pane keeps
// its retry loop; once it gave up the pane is parked on Reattach and the session list brings it back. TerminalTab's
// real methods run on the fake DOM; app.js's reattachSession is lifted into a vm. Fixtures use made-up names.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const nm = require("../static/notifymodel.js");
const { sessionConn } = require("../static/activity.js");
const { TerminalTab } = require("../static/terminal-tab.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const PARKED = "Detached · the agent is still running";
const FAILED = "Could not reattach · the agent is still running";
const REC = {
  trying: { id: "s1", status: "detached", activity: "detached", reattach: "trying" },
  failed: { id: "s1", status: "detached", activity: "detached", reattach: "failed" },
  live: { id: "s1", status: "live", activity: "working" },
  exited: { id: "s1", status: "exited", activity: "done", exited: true },
};
const GLOBALS = ["document", "window", "mobileActive", "paneBarModel", "sys", "sysNoteSignedOut", "closeTabEverywhere", "restartSession",
  "probeServer", "sessionRecord", "reattachSession"];

function setup(t, over) {
  const o = Object.assign({ phone: false, probe: "ok", rec: REC.failed }, over || {});
  const doc = { activeElement: null };
  doc.createElement = (tag) => new Node(tag, doc);
  doc.createTextNode = (s) => new Text(s);
  const real = { setTimeout, clearTimeout, setInterval, clearInterval };
  const w = { o, connects: 0, posts: [], timers: new Map(), tickers: new Set(), statuses: [] };
  let n = 0;
  global.document = doc;
  global.window = { innerWidth: 1280 };
  global.mobileActive = () => o.phone;
  global.paneBarModel = nm.paneBarModel;
  global.sys = { signedOut: false };
  global.sysNoteSignedOut = () => { global.sys.signedOut = true; };
  global.closeTabEverywhere = () => {};
  global.restartSession = () => {};
  global.probeServer = async () => o.probe;
  global.sessionRecord = async () => (o.rec === "unknown" ? { status: "unknown", restartBlocked: false } : sessionConn(o.rec || undefined));
  global.reattachSession = (id) => new Promise((res) => w.posts.push({ id, answer: res }));
  global.setTimeout = (fn, ms) => { w.timers.set(++n, { fn, ms }); return n; };
  global.clearTimeout = (id) => { w.timers.delete(id); };
  global.setInterval = () => { w.tickers.add(++n); return n; };
  global.clearInterval = (id) => { w.tickers.delete(id); };
  t.after(() => { Object.assign(global, real); for (const k of GLOBALS) delete global[k]; });
  const tab = Object.create(TerminalTab.prototype);
  tab.id = "s1"; tab.retries = 0; tab.activityState = "detached";
  tab.el = new Node("div", doc);
  tab.fit = () => {};
  const setStatus = (s) => { tab.statusText = s; w.statuses.push(s); };
  tab.setStatus = setStatus;
  // What connect() does to the pane's state, without an xterm or a socket.
  const src = read("terminal-tab.js");
  const body = src.slice(src.indexOf("\n  connect() {"), src.indexOf("    const proto = location.protocol"));
  assert.ok(/this\.clearRetry\(\);[\s\S]*this\.detachedParked = false;[\s\S]*this\.hideTrouble\(\);/.test(body), "connect clears the parked state");
  tab.connect = () => {
    w.connects++;
    tab.clearRetry(); tab.signedParked = false; tab.detachedParked = false; tab.reattachFailed = false; tab.hideTrouble(); setStatus("connecting…");
  };
  return Object.assign(w, { tab, doc,
    lose: async () => { setStatus("reconnecting…"); tab.scheduleRetry(); await tab.diagnose(); }, // what the socket's onclose does
    bar: () => tab.el.children[0],
    msg: () => { const b = tab.el.children[0]; return b && (b.querySelector(".pane-bar-msg") || b.children[0]).textContent; },
    buttons: () => (tab.el.children[0] ? tab.el.children[0].children.filter((c) => c.tag === "button" && !c.hidden) : []),
    labels() { return this.buttons().map((c) => c.textContent); },
    press() { this.buttons().slice(-1)[0].click(); },
  });
}
const settle = () => new Promise((r) => setImmediate(r));
async function answer(p, got) { p.posts[p.posts.length - 1].answer(got); await settle(); await settle(); }

test("signed in again elsewhere before Reattach fails: the bar is Reattach again once the page knows (#484 review)", async (t) => {
  for (const phone of [false, true]) {
    const p = setup(t, { rec: REC.failed, phone });
    await p.lose();
    global.sys.signedOut = true; // another call's 401
    p.tab.reattach();
    await answer(p, "failed");
    global.sys.signedOut = false; // the next good poll
    p.tab.resumeAfterSignIn();
    p.tab.learnConn(sessionConn(REC.failed));
    if (!phone) assert.deepStrictEqual([p.msg(), p.labels()], [FAILED, ["Reattach"]]);
    assert.strictEqual(p.connects, 0, "a parked pane opens no socket");
    assert.strictEqual(p.tab.detachedParked, true);
  }
});

test("trying: the pane keeps its loop, its countdown and Retry now", async (t) => {
  const p = setup(t, { rec: REC.trying });
  await p.lose();
  assert.match(p.msg(), /^Detached · reconnecting in \d+ s$/);
  assert.deepStrictEqual(p.labels(), ["Retry now"]);
  assert.strictEqual(p.timers.size, 1, "a retry is armed");
  assert.strictEqual(p.tab.statusText, "reconnecting…");
});

test("trying: Retry now asks the server, then reconnects; the loop waits meanwhile", async (t) => {
  for (const got of ["attached", "failed"]) {
    const p = setup(t, { rec: REC.trying });
    await p.lose();
    p.press();
    assert.deepStrictEqual(p.posts.map((x) => x.id), ["s1"]);
    assert.strictEqual(p.connects, 0, "not before the answer");
    assert.strictEqual(p.timers.size, 0, "no retry fires under the request");
    assert.strictEqual(p.msg(), "Detached · reconnecting");
    assert.deepStrictEqual(p.labels(), ["Reattaching…"]);
    assert.strictEqual(p.buttons()[0].disabled, true);
    await answer(p, got);
    assert.strictEqual(p.connects, 1, got);
  }
});

for (const phone of [false, true]) {
  const where = phone ? "phone: " : "desktop: ";

  test(where + "gave up: the pane is parked, says the agent runs, retries nothing and never says reconnecting", async (t) => {
    const p = setup(t, { phone });
    await p.lose();
    assert.strictEqual(p.msg(), PARKED);
    assert.deepStrictEqual(p.labels(), ["Reattach"]);
    assert.strictEqual(p.timers.size, 0, "no retry armed");
    assert.strictEqual(p.tickers.size, 0, "nothing left to count down");
    assert.strictEqual(p.tab.statusText, "detached");
    assert.ok(!/reconnecting|retrying/.test(p.bar().textContent), p.bar().textContent);
    p.tab.learnConn(sessionConn(REC.failed));
    assert.strictEqual(p.connects, 0);
    assert.strictEqual(p.tab.el.children.length, 1);
  });

  test(where + "Reattach shows the wait, survives a repaint, and a second click sends nothing", async (t) => {
    const p = setup(t, { phone });
    await p.lose();
    const btn = p.buttons()[0];
    btn.click(); btn.click(); p.tab.reattach();
    assert.strictEqual(p.posts.length, 1);
    p.tab.showTrouble("gave-up"); // a repaint of the bar
    p.tab.learnConn(sessionConn(REC.failed)); // and a poll
    assert.deepStrictEqual(p.labels(), ["Reattaching…"]);
    assert.strictEqual(p.buttons()[0].disabled, true);
    assert.strictEqual(p.buttons()[0].getAttribute("aria-busy"), "true");
    assert.strictEqual(p.msg(), PARKED);
    await answer(p, "attached");
    assert.strictEqual(p.connects, 1);
    assert.strictEqual(p.tab.el.children.length, 0, "no bar over a connected terminal");
  });

  test(where + "a failed Reattach says so, gives the button back, and the next press clears the message", async (t) => {
    const p = setup(t, { phone });
    await p.lose();
    const bar = p.bar(), btn = p.buttons()[0];
    p.press();
    await answer(p, "failed");
    assert.strictEqual(p.msg(), FAILED);
    assert.deepStrictEqual(p.labels(), ["Reattach"]);
    assert.strictEqual(p.buttons()[0].disabled, false);
    assert.strictEqual(p.buttons()[0].getAttribute("aria-busy"), null);
    assert.strictEqual(p.connects, 0, "still parked");
    assert.strictEqual(p.timers.size, 0);
    assert.strictEqual(p.bar(), bar, "the same bar: the button keeps keyboard focus");
    assert.strictEqual(p.buttons()[0], btn);
    p.tab.learnConn(sessionConn(REC.failed));
    assert.strictEqual(p.msg(), FAILED, "a poll does not wipe the answer");
    p.press();
    assert.strictEqual(p.posts.length, 2);
    assert.strictEqual(p.msg(), PARKED);
  });

  test(where + "ended (409) and not listed (404) show the ended bar", async (t) => {
    for (const [got, rec] of [["ended", REC.exited], ["gone", null]]) {
      const p = setup(t, { phone });
      await p.lose();
      p.o.rec = rec;
      p.press();
      await answer(p, got);
      assert.strictEqual(p.tab.ended, true, got);
      assert.deepStrictEqual(p.labels(), got === "ended" ? ["Restart", "Close"] : ["Close"]);
      assert.strictEqual(p.connects, 0);
    }
  });
}

test("ended (409) but the list cannot be read yet: the usual loop settles it, the pane is not stuck", async (t) => {
  const p = setup(t);
  await p.lose();
  p.o.rec = "unknown";
  p.press();
  await answer(p, "ended");
  assert.strictEqual(!!p.tab.ended, false);
  assert.strictEqual(p.timers.size, 1, "a retry is armed");
});

test("no answer from the server: the pane goes to the lost-connection line, and claims nothing about the agent", async (t) => {
  const p = setup(t);
  await p.lose();
  p.o.probe = "unreachable";
  p.press();
  await answer(p, "unreachable");
  assert.match(p.msg(), /^Lost connection · retrying in \d+ s$/);
  assert.deepStrictEqual(p.labels(), ["Retry now"]);
  assert.strictEqual(p.timers.size, 1);
  assert.strictEqual(p.tab.statusText, "reconnecting…");
  // The server is back and still says it gave up: parked again.
  p.o.probe = "ok";
  await p.tab.diagnose();
  assert.strictEqual(p.msg(), PARKED);
  assert.strictEqual(p.timers.size, 0);
});

test("a daemon that is restarting still leads to the lost-connection line, not to Reattach", async (t) => {
  for (const o of [{ probe: "unreachable" }, { rec: "unknown" }]) {
    const p = setup(t, o);
    await p.lose();
    assert.match(p.msg(), /^Lost connection/);
    assert.strictEqual(p.timers.size, 1);
  }
});

test("401 on Reattach: the pane is signed out, and signing in brings it back", async (t) => {
  const p = setup(t);
  await p.lose();
  p.press();
  global.sysNoteSignedOut(); // what api() does on any 401
  await answer(p, "unauthorized");
  assert.strictEqual(p.msg(), "Signed out · this terminal reconnects after you sign in");
  assert.strictEqual(p.connects, 0);
  global.sys.signedOut = false;
  p.tab.resumeAfterSignIn();
  assert.strictEqual(p.connects, 1);
});

test("a parked pane comes back by itself when the list says live, or that the server is trying again", async (t) => {
  for (const rec of [REC.live, REC.trying]) {
    const p = setup(t);
    await p.lose();
    p.tab.learnConn(sessionConn(rec));
    assert.strictEqual(p.connects, 1, rec.status);
    p.tab.learnConn(sessionConn(rec));
    assert.strictEqual(p.connects, 1, "once");
  }
});

test("a parked pane whose session another tab reattached and holds says so, and does not take it away", async (t) => {
  const p = setup(t);
  await p.lose();
  p.tab.learnConn(sessionConn({ ...REC.live, attached: true }));
  assert.strictEqual(p.connects, 0);
  assert.strictEqual(p.msg(), "Another tab or window took over this session.");
  assert.deepStrictEqual(p.labels(), ["Take back"]);
  assert.strictEqual(p.tab.statusText, "taken over");
});

test("a parked pane shows the ended bar when the list says exited, blocked or gone", async (t) => {
  for (const [rec, want] of [[REC.exited, ["Restart", "Close"]], [{ ...REC.exited, restart_blocked: true }, ["Close"]], [undefined, ["Close"]]]) {
    const p = setup(t);
    await p.lose();
    p.tab.learnConn(sessionConn(rec));
    assert.strictEqual(p.tab.ended, true);
    assert.deepStrictEqual(p.labels(), want);
    assert.strictEqual(p.connects, 0);
  }
});

test("the list parks a pane that is still counting down once the server gave up; it never touches a healthy one", async (t) => {
  const p = setup(t, { rec: REC.trying });
  p.tab.learnConn(sessionConn(REC.failed));
  p.tab.learnConn(sessionConn(REC.exited));
  assert.strictEqual(p.tab.el.children.length, 0, "a pane with no trouble ignores an old list");
  assert.strictEqual(!!p.tab.ended, false);
  await p.lose();
  p.tab.learnConn(sessionConn(REC.live));
  assert.strictEqual(p.timers.size, 1, "a live record leaves the loop to reconnect");
  p.tab.learnConn(sessionConn(REC.failed));
  assert.strictEqual(p.msg(), PARKED);
  assert.strictEqual(p.timers.size, 0);
});

test("a tab closed while the request runs does nothing with the answer", async (t) => {
  const p = setup(t);
  await p.lose();
  p.press();
  p.tab.closed = true;
  await answer(p, "attached");
  assert.strictEqual(p.connects, 0);
});

test("the window crossing the phone width while parked repaints the other bar, one at a time", async (t) => {
  const p = setup(t);
  await p.lose();
  p.o.phone = true;
  p.press();
  assert.strictEqual(p.tab.el.children.length, 1);
  assert.strictEqual(p.bar().className, "pane-trouble");
  assert.deepStrictEqual(p.labels(), ["Reattaching…"]);
  p.o.phone = false;
  await answer(p, "failed");
  assert.strictEqual(p.tab.el.children.length, 1);
  assert.strictEqual(p.bar().className, "pane-bar");
  assert.strictEqual(p.msg(), FAILED);
});

// ---- app.js: the request and the poll ----
const app = read("app.js");
function lift(from, to) { const a = app.indexOf(from), b = app.indexOf(to, a); assert.ok(a >= 0 && b > a, from); return app.slice(a, b); }
function request(fetchImpl) {
  const ctx = { AbortController, setTimeout, clearTimeout, Error, noted: 0, calls: [], sysNoteSignedOut() { ctx.noted++; } };
  ctx.fetch = (url, opts) => { ctx.calls.push([url, opts.method]); return fetchImpl(url, opts); };
  vm.createContext(ctx);
  // No activity.js here: reattachSession must not lean on a page global that a vm lacks.
  vm.runInContext(read("deadline.js").replace(/if \(typeof module[\s\S]*$/, "") + lift("function api(", "const $ = ") +
    lift("const REATTACH_MS", "// probeServer classifies"), ctx);
  return ctx;
}
const reply = (status, body) => async () => ({ ok: status < 300, status, statusText: "", headers: { get: () => null },
  json: async () => { if (body === undefined) throw new Error("no body"); return body; } });

test("reattachSession: one POST, and each answer has its word", async () => {
  const cases = [
    [reply(204), "attached"], [reply(409, { error: "x", code: "ended" }), "ended"], [reply(409, { code: "other" }), "failed"],
    [reply(404, { error: "x" }), "gone"], [reply(503, { code: "reattach_failed" }), "failed"], [reply(500), "failed"], [reply(403), "failed"],
    [reply(502), "unreachable"], [reply(503), "unreachable"], [reply(504), "unreachable"],
    [reply(401), "unauthorized"], [async () => { throw new TypeError("Failed to fetch"); }, "unreachable"],
  ];
  for (const [impl, want] of cases) {
    const ctx = request(impl);
    assert.strictEqual(await ctx.reattachSession("a b"), want);
    assert.deepStrictEqual(ctx.calls, [["/api/sessions/a%20b/reattach", "POST"]]);
    assert.strictEqual(ctx.noted, want === "unauthorized" ? 1 : 0);
  }
});

test("reattachSession: a request that never answers is given up, so the button cannot stay busy", async () => {
  const ctx = request(() => new Promise(() => {}));
  ctx.setTimeout = (fn) => { setImmediate(fn); return 1; };
  assert.strictEqual(await ctx.reattachSession("s1"), "unreachable");
});

test("app.js: the session poll that is there feeds the panes, and asks for nothing more", () => {
  const poll = app.slice(app.indexOf("async function refreshSessionsRun()"));
  const run = poll.slice(0, poll.indexOf("\n}\n"));
  assert.match(run, /t\.learnConn\(sessionConn\(sessById\.get\(t\.id\)\)\)/);
  assert.ok(run.indexOf("learnConn") < run.indexOf("if (holdList()) return lastSessions;"), "a held list does not hold the panes");
  assert.match(run, /tabNeedWhy\(s\) \|\| /, "the tab's dot learns that the server gave up");
  assert.match(lift("async function sessionRecord", "\n}\n"), /sessionConn\(/, "diagnose and the poll read a record the same way");
});
