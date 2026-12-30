"use strict";
// #495: the terminal of a session that was started again goes on with the new one. TerminalTab's real methods (take, goOn, connect, the
// ended and trouble bars, diagnose, reattach) on the fake DOM; stood in: xterm and the socket.
const test = require("node:test");
const assert = require("node:assert");
const { Node, Text } = require("./fakedom.js");
const nm = require("../static/notifymodel.js");
const { TerminalTab } = require("../static/terminal-tab.js");

const tick = () => new Promise((r) => setImmediate(r));

function setup(t, over) {
  const o = Object.assign({ phone: false }, over);
  const doc = { activeElement: null, createElement: (tag) => new Node(tag, doc), createTextNode: (s) => new Text(s) };
  const w = { o, sockets: [], probe: null, record: null, posts: [], focused: 0, timers: new Map(), typing: false };
  let n = 0;
  class WebSocket {
    constructor(url) { this.url = url; this.readyState = 0; this.sent = []; this.shut = 0; w.sockets.push(this); }
    send(m) { this.sent.push(m); }
    close() { this.shut++; this.readyState = 2; }
    open() { this.readyState = 1; this.onopen(); }
  }
  WebSocket.OPEN = 1;
  const set = {
    document: doc, window: { innerWidth: 1280 }, location: { protocol: "http:", host: "h" }, WebSocket, mobileActive: () => o.phone, paneBarModel: nm.paneBarModel,
    sys: { signedOut: false }, lastSessions: [], closeTabEverywhere() {}, restartSession() {}, escOwnedBy: () => w.typing,
    probeServer: () => new Promise((r) => { w.probe = r; }), sessionRecord: () => new Promise((r) => { w.record = r; }),
    reattachSession: () => new Promise((r) => { w.posts.push(r); }),
    setTimeout: (fn, ms) => { w.timers.set(++n, { fn, ms }); return n; }, clearTimeout: (id) => { w.timers.delete(id); }, setInterval: () => ++n, clearInterval() {},
  };
  const was = Object.fromEntries(Object.keys(set).map((k) => [k, Object.getOwnPropertyDescriptor(global, k)]));
  for (const k of Object.keys(set)) Object.defineProperty(global, k, { value: set[k], configurable: true, writable: true });
  t.after(() => { for (const k of Object.keys(set)) if (was[k]) Object.defineProperty(global, k, was[k]); else delete global[k]; });
  const tab = Object.create(TerminalTab.prototype);
  Object.assign(tab, { id: "s1", name: "docs", retries: 0, el: new Node("div", doc), resets: 0, written: [] });
  tab.term = { rows: 24, cols: 80, reset() { tab.resets++; }, write(d) { tab.written.push(d); } };
  tab.fit = () => {};
  tab.grabFocus = () => { w.focused++; };
  w.last = () => w.sockets[w.sockets.length - 1];
  w.text = () => tab.el.textContent;
  w.goOn = (id, over, asked) => { tab.take(id || "s4", Object.assign({ id: id || "s4", name: "docs", cwd: "/w", runtime: "container" }, over), asked); tab.goOn(); };
  return Object.assign(w, { tab });
}

test("the tab connects to the new session, once, in a cleared terminal, and what the old socket still says is not its business", (t) => {
  const w = setup(t);
  w.tab.connect();
  const old = w.last();
  old.open();
  assert.strictEqual(w.focused, 1);
  w.goOn();
  assert.deepStrictEqual(w.sockets.map((s) => s.url), ["ws://h/ws/s1", "ws://h/ws/s4"]);
  assert.deepStrictEqual([old.shut, w.tab.id, w.tab.name, w.tab.cwd, w.tab.runtime, w.tab.resets], [1, "s4", "docs", "/w", "container", 2]);
  w.last().open();
  assert.strictEqual(w.tab.statusText, "connected");
  old.onmessage({ data: "late" });
  old.onerror();
  old.onclose({ code: 1006 });
  old.onopen();
  assert.deepStrictEqual([w.tab.statusText, w.tab.written, w.timers.size], ["connected", [], 0], "no retry, no takeover, no output of the ended one");
});

test("the new session's socket takes no keyboard from the place the person types in, and takes it back when they type nowhere", (t) => {
  for (const typing of [true, false]) {
    const w = setup(t);
    w.goOn(); // a tab that had no socket yet: it is a reconnect all the same
    w.typing = typing;
    w.last().open();
    assert.strictEqual(w.focused, typing ? 0 : 1);
  }
});

test("the ended bar goes, on the desktop and the phone, and the pane can end again", (t) => {
  for (const phone of [false, true]) {
    const w = setup(t, { phone });
    w.tab.markEnded(true, false);
    assert.match(w.text(), /ended/i);
    w.goOn();
    assert.strictEqual(w.text(), "", phone ? "phone" : "desktop");
    assert.strictEqual(w.tab.ended, false);
    w.tab.markEnded(true, false);
    assert.match(w.text(), /ended/i);
  }
});

test("a tab that another page had taken over stays parked: the new session is that page's", (t) => {
  const w = setup(t);
  w.tab.connect();
  w.last().onclose({ code: 4001 });
  assert.strictEqual(w.tab.statusText, "taken over");
  w.goOn();
  assert.strictEqual(w.sockets.length, 1, "no socket: it would put the other page out");
  assert.strictEqual(w.tab.statusText, "taken over");
  assert.match(w.text(), /Take back|took over|taken over|another/i);
  w.tab.retryNow(); // Restart was pressed here (app.js restartSessionRun)
  assert.strictEqual(w.last().url, "ws://h/ws/s4");
});

test("a new session that another page is on already is said to be there, not taken from it", (t) => {
  for (const before of ["connected", "ended", "reconnecting"]) {
    const w = setup(t);
    w.tab.connect();
    w.last().open();
    if (before === "ended") w.tab.markEnded(true, false);
    if (before === "reconnecting") w.last().onclose({ code: 1006 });
    const n = w.sockets.length;
    w.goOn("s4", { attached: true }); // Restart was pressed on the other page: it is connected before this one's poll names s4
    assert.strictEqual(w.sockets.length, n, before + ": no socket, it would put the other page out");
    assert.deepStrictEqual([w.tab.statusText, w.tab.ended, w.timers.size, w.tab.elsewhere], ["taken over", false, 0, true], before);
    w.tab.retryNow(); // Take back, or tabs.js tabsRetake
    assert.deepStrictEqual([w.last().url, w.tab.elsewhere], ["ws://h/ws/s4", false], "it gave way once");
    w.last().open();
    w.goOn("s7", { attached: false }); // the next restart is judged by its own record
    assert.strictEqual(w.last().url, "ws://h/ws/s7");
  }
});

test("asked for on this page, the new session is this page's, whoever was faster; one it had lost before stays where it is", (t) => {
  const w = setup(t);
  w.tab.connect();
  w.tab.markEnded(true, false);
  w.goOn("s4", { attached: true }, true);
  assert.strictEqual(w.last().url, "ws://h/ws/s4");
  w.last().onclose({ code: 4001 });
  assert.strictEqual(w.tab.elsewhere, false, "put out is not giving way: it does not come back by itself");
  for (const asked of [true, false]) {
    w.goOn("s7", { attached: true }, asked);
    assert.deepStrictEqual([w.last().url, w.tab.statusText, w.tab.elsewhere], ["ws://h/ws/s4", "taken over", false]);
  }
});

test("a retry, a diagnose and a Reattach that were on their way for the old session do nothing to the new one", async (t) => {
  let w = setup(t);
  w.tab.connect();
  w.last().onclose({ code: 1006 }); // a retry is armed and the server is asked what is up
  assert.strictEqual(w.timers.size, 1);
  w.goOn();
  assert.strictEqual(w.timers.size, 0, "the old retry is not armed any more");
  w.last().onclose({ code: 1006 }); // the new one drops too: a retry of its own, and a second question
  w.probe("ok");
  await tick();
  w.record({ status: null });
  await tick();
  assert.strictEqual(w.tab.ended, true, "its own answer counts");

  w = setup(t);
  w.tab.connect();
  w.last().onclose({ code: 1006 });
  w.probe("ok");
  await tick();
  const oldAnswer = w.record;
  w.goOn();
  w.last().onclose({ code: 1006 });
  oldAnswer({ status: "exited" });
  await tick();
  assert.strictEqual(w.tab.ended, false, "s1 has exited; s4 has not");

  w = setup(t);
  w.tab.parkDetached();
  w.tab.reattach();
  assert.strictEqual(w.posts.length, 1);
  w.goOn();
  w.posts[0]("gone");
  await tick();
  w.record({ status: null });
  await tick();
  assert.deepStrictEqual([w.tab.ended, w.tab.detachedParked, w.sockets.length], [false, false, 1]);
  assert.ok(!w.tab.reattaching, "Reattach works for the new one");
});

test("a closed tab is not connected again", (t) => {
  const w = setup(t);
  w.tab.closed = true;
  w.goOn();
  assert.strictEqual(w.sockets.length, 0);
});
