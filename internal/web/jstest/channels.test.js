"use strict";
// Settings > Telegram (channels.js) in a vm over the shared fake DOM, with the server a stub: what each state shows, what a press sends, and
// that the token is gone after it. The words and the sums are channelsmodel.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const model = require("../static/channelsmodel.js");

// What the shared fake DOM leaves out and this page uses: listeners, text in append, a focus that has options.
Node.prototype.addEventListener = function (t, f) { ((this.listeners = this.listeners || {})[t] = this.listeners[t] || []).push(f); };
Node.prototype.fire = function (t) { return Promise.all(((this.listeners || {})[t] || []).map((f) => f({ preventDefault() {} }))); };
const append = Node.prototype.append;
Node.prototype.append = function (...cs) { append.apply(this, cs.map((c) => (typeof c === "string" ? new Text(c) : c))); };

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };
const TOKEN = "a-made-up-token";

const QR = Array.from({ length: 21 }, (_, y) => Array.from({ length: 21 }, (_, x) => ((x * y + x) % 3 ? "1" : "0")).join(""));
const chan = (over) => Object.assign({ name: "telegram", title: "Telegram", state: "off", address: "", host_ok: false, levels: {}, switches: {}, stats: {} }, over);
const on = (over) => chan(Object.assign({ state: "on", bot: { name: "@x_bot", url: "https://t.me/x_bot" }, person: { id: "4", name: "Ada" }, address: "https://box.example" }, over));
const view = (c, over) => Object.assign({
  channels: [c], away_minutes: 10, store_ready: true, store_locked: false, store_locks: true,
  projects: [
    { name: 'we"b', known: true, may_host: true, apps: [{ name: "cost", title: "Cost report" }] },
    { name: "notes", known: true, apps: null }, { name: "other", known: false, apps: [{ name: "z", title: "Z" }] },
  ],
}, over);

function page(first, over) {
  const doc = { activeElement: null, hidden: false };
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (_, t) => new Node(t, doc);
  doc.body = doc.createElement("body");
  const root = doc.createElement("div");
  root.id = "channels-body";
  doc.body.appendChild(root);
  doc.getElementById = (id) => (id === "channels-body" ? root : null);
  const srv = { view: first, calls: [], hold: null, fail: null, code: { link: "https://t.me/x_bot?start=abc", qr: QR } };
  const clock = { now: Date.parse("2026-12-25T10:00:00Z"), f: null };
  const box = {
    document: doc, window: { innerWidth: 1280 }, location: { origin: "https://box.example" }, console, Promise, JSON, Map, Set, Math, Object, Array, Number, String, Error,
    Date: Object.assign(function () {}, { now: () => clock.now, parse: Date.parse }),
    setInterval: (f) => { clock.f = f; return 7; }, clearInterval: (n) => { if (n === 7) clock.f = null; },
    withDeadline: (_, run) => run(undefined),
    storeState: { platform: "linux" }, renderUnlockForm: (slot, done) => { srv.unlocked = done; slot.append(new Node("input", doc)); },
    opened: [], openSettings: (t) => box.opened.push(t),
    api: async (p, o) => {
      const method = (o && o.method) || "GET";
      if (method === "GET") { srv.reads = (srv.reads || 0) + 1; return srv.view; }
      srv.calls.push([method, p.replace("/api/channels", ""), JSON.parse(o.body)]);
      if (srv.hold) await srv.hold;
      if (srv.fail) { const e = Object.assign(new Error(srv.fail.message), srv.fail); srv.fail = null; throw e; }
      if (p.endsWith("/pair")) return Object.assign({ expires: new Date(clock.now + 600000).toISOString() }, srv.code);
      if (srv.next) { srv.view = srv.next; srv.next = null; }
      return srv.view;
    },
  };
  Object.assign(box, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["svgicon.js", "channelsmodel.js", "channels.js"]) vm.runInContext(read(f), ctx);
  const all = (sel) => root.querySelectorAll(sel);
  const ctl = (key) => all("[data-chan]").find((e) => e.dataset.chan === key);
  return {
    box, doc, root, srv, clock, ctl, all,
    run: (js) => vm.runInContext(js, ctx),
    text: () => root.textContent,
    load: async () => { vm.runInContext("loadChannels()", ctx); await tick(); },
    press: async (key) => { ctl(key).click(); await tick(); },
    pick: async (key, value) => { const c = ctl(key); c.value = value; c.fire("change"); await tick(); },
    // later: `s` seconds go by.
    later: async (s) => { for (let i = 0; i < s; i++) { clock.now += 1000; if (clock.f) clock.f(); await tick(); } },
  };
}
const posts = (p, what) => p.srv.calls.filter((c) => c[1].endsWith(what));

test("without a store the page sends to Credentials; a locked one is unlocked here, and the page goes on", async () => {
  const p = page(view(chan(), { store_ready: false }));
  await p.load();
  assert.match(p.text(), /Set up the encrypted store first/);
  await p.press("creds");
  assert.deepStrictEqual([...p.box.opened], ["creds"]);

  const l = page(view(chan(), { store_locked: true }));
  await l.load();
  assert.match(l.text(), /Unlock it to connect Telegram/);
  l.srv.view = view(chan());
  l.srv.unlocked();
  await tick();
  assert.match(l.text(), /send \/newbot, and copy the token it gives you\./);

  const mac = page(view(on({ state: "store" })), { storeState: { platform: "darwin" } });
  await mac.load();
  assert.match(mac.text(), /Unlock the encrypted store to start Telegram again\./);
  assert.ok(mac.ctl("creds"), "the Keychain has no passphrase to type");
});

test("the token: one password field, one request, and nothing of it is left, whatever the answer", async () => {
  const p = page(view(chan()));
  await p.load();
  const field = p.ctl("token");
  assert.strictEqual(field.type, "password");
  assert.strictEqual(field.autocomplete, "off");
  const form = p.all("form")[0];
  field.value = ""; // a browser's empty field
  await form.fire("submit");
  assert.match(p.text(), /Paste the token first/);
  assert.strictEqual(p.srv.calls.length, 0);

  for (const fail of [{ status: 400, code: "token_refused", message: "x" }, { status: 502, code: "unreachable", message: "x" }, { message: "Failed to fetch" }]) {
    field.value = "  " + TOKEN + " ";
    p.srv.fail = fail;
    await form.fire("submit");
    assert.strictEqual(field.value, "", String(fail.code));
    assert.strictEqual(p.all('[role="alert"]').filter((e) => !e.hidden && e.textContent).length, 1);
  }
  assert.deepStrictEqual(p.srv.calls[0], ["POST", "/telegram/connect", { token: TOKEN }]);

  field.value = TOKEN;
  p.srv.next = view(chan({ state: "unpaired", bot: { name: "@x_bot", url: "https://t.me/x_bot" } }));
  await form.fire("submit");
  assert.strictEqual(field.value, "");
  assert.match(p.text(), /Connect your phone/);
  assert.ok(!p.run("JSON.stringify([chanSt.view, chanSt.note, chanSt.code, chanSt.draft])").includes(TOKEN));
});

test("the token is cleared when the page is left while the request is under way", async () => {
  const p = page(view(chan()));
  await p.load();
  const field = p.ctl("token");
  field.value = TOKEN;
  let go;
  p.srv.hold = new Promise((r) => { go = r; });
  const sent = p.all("form")[0].fire("submit");
  p.run("channelsLeave()");
  assert.strictEqual(field.value, "");
  assert.strictEqual(p.root.children.length, 0);
  go();
  await sent;
  assert.strictEqual(p.root.children.length, 0, "the late answer draws nothing");
});

test("pairing: one code, asked every 2 s until somebody is there; the code ends, and a new one is one press", async () => {
  const p = page(view(chan({ state: "unpaired", bot: { name: "@x_bot", url: "https://t.me/x_bot" } })));
  await p.load();
  assert.strictEqual(posts(p, "/pair").length, 1);
  assert.strictEqual(p.ctl("open").getAttribute("href"), "https://t.me/x_bot?start=abc");
  assert.strictEqual(p.ctl("open").getAttribute("rel"), "noopener noreferrer");
  const svg = p.all("svg")[0];
  assert.strictEqual(svg.getAttribute("viewBox"), "0 0 29 29");
  assert.strictEqual(Number(svg.getAttribute("width")) % 29, 0, "a module is a whole number of pixels");
  assert.strictEqual(p.all("rect")[0].getAttribute("fill"), "#fff");
  assert.strictEqual(p.all("path")[0].getAttribute("d"), model.chanQR(QR).d);
  assert.match(p.text(), /This code works for 10:00 more/);
  const reads = p.srv.reads;
  await p.later(10);
  assert.strictEqual(p.srv.reads - reads, 5);
  assert.match(p.text(), /This code works for 9:50 more/);
  assert.strictEqual(p.all("svg")[0], svg, "the code is not drawn again while it is the same");
  p.clock.now += 590000;
  await p.later(1);
  assert.match(p.text(), /The code has ended/);
  assert.strictEqual(p.all("svg").length, 0);
  assert.strictEqual(posts(p, "/pair").length, 1, "a new one only when it is asked for");
  await p.press("new");
  assert.strictEqual(posts(p, "/pair").length, 2);
  assert.strictEqual(p.all("svg").length, 1);
  p.srv.view = view(on());
  await p.later(2);
  assert.match(p.text(), /Connected to Ada/);
  assert.strictEqual(p.run("chanSt.code"), null);
});

test("a hidden tab asks nothing, and a page that was left has no clock", async () => {
  const p = page(view(chan({ state: "unpaired" })));
  await p.load();
  p.doc.hidden = true;
  const reads = p.srv.reads;
  await p.later(20);
  assert.strictEqual(p.srv.reads, reads);
  p.run("channelsLeave()");
  assert.strictEqual(p.clock.f, null);
});

test("the first pairing fills in the address this page was opened with; one that only means this machine is not saved", async () => {
  const p = page(view(on({ address: "" })));
  p.srv.next = view(on());
  await p.load();
  await p.later(1);
  assert.deepStrictEqual(posts(p, "/address"), [["PUT", "/telegram/address", { address: "https://box.example" }]]);
  assert.strictEqual(p.ctl("address").value, "https://box.example");
  const here = page(view(on({ address: "" })), { location: { origin: "http://127.0.0.1:8899" } });
  await here.load();
  await here.later(3);
  assert.strictEqual(here.srv.calls.length, 0);
  assert.match(here.text(), /Write the address your phone uses for CuliBox/);
});

test("the projects: a list each, none for another agent, and a name is compared, never read as a selector", async () => {
  const p = page(view(on({ levels: { 'we"b': "read" } })));
  await p.load();
  assert.deepStrictEqual(p.all("select").map((s) => s.dataset.chan), ["all", 'level:we"b', "level:notes", "away"]);
  assert.match(p.text(), /otherNot available for this agent/);
  assert.ok(!p.text().includes("Z"), "nor its apps");
  assert.strictEqual(p.ctl('app:we"b:cost').disabled, false);
  p.srv.next = view(on({ levels: { 'we"b': "off" } }));
  p.ctl('level:we"b').focus();
  await p.pick('level:we"b', "off");
  assert.deepStrictEqual(posts(p, "/levels")[0], ["PUT", "/telegram/levels", { levels: { 'we"b': "off" } }]);
  assert.strictEqual(p.ctl('app:we"b:cost').disabled, true, "an app says nothing while its project is Off");
  assert.match(p.text(), /Nothing is sent yet/);
  assert.strictEqual(p.doc.activeElement, p.ctl('level:we"b'));
  p.srv.next = view(on({ levels: { 'we"b': "answer", notes: "answer" } }));
  await p.pick("all", "answer");
  assert.deepStrictEqual(posts(p, "/levels")[1][2], { levels: { 'we"b': "answer", notes: "answer" } });
  assert.strictEqual(p.ctl("all").value, "");
});

test("the line of a shared box comes and goes with the data, and the list it stands under stays the same one", async () => {
  const p = page(view(on({ levels: { 'we"b': "answer", notes: "name" }, lowered: { 'we"b': "notes" } })));
  await p.load();
  const list = p.ctl('level:we"b');
  const line = p.all(".chan-low");
  assert.deepStrictEqual(line.map((e) => [e.textContent, e.hidden]), [["Shares a box with notes, so the lower level counts: Name only.", false], ["", true]]);
  p.srv.next = view(on({ levels: { 'we"b': "answer", notes: "read" }, lowered: { 'we"b': "notes" } }));
  await p.pick("level:notes", "read");
  assert.match(line[0].textContent, /counts: Read\.$/);
  p.srv.view = view(on({ levels: { 'we"b': "answer", notes: "read" } }));
  await p.later(16);
  assert.deepStrictEqual([line[0].textContent, line[0].hidden], ["", true]);
  assert.strictEqual(p.ctl('level:we"b'), list);
});

test("two lists changed at once are two requests in order; a refused one goes back and says so in its row", async () => {
  const p = page(view(on({ levels: { 'we"b': "read", notes: "read" } })));
  await p.load();
  let go;
  p.srv.hold = new Promise((r) => { go = r; });
  p.srv.fail = { status: 500, code: "failed", message: "That did not work." };
  p.ctl('level:we"b').value = "name";
  p.ctl('level:we"b').fire("change");
  await p.pick("level:notes", "off");
  assert.strictEqual(p.srv.calls.length, 1);
  go();
  p.srv.hold = null;
  await tick();
  assert.deepStrictEqual(posts(p, "/levels").map((c) => c[2].levels), [{ 'we"b': "name" }, { notes: "off" }]);
  assert.strictEqual(p.ctl('level:we"b').value, "read");

  p.srv.fail = { status: 500, code: "failed", message: "That did not work." };
  await p.pick('level:we"b', "name");
  const row = p.all("li").find((li) => li.textContent.includes('we"b'));
  assert.match(row.textContent, /That did not work\./);
});

test("a slow read that is older than a change does not take it back", async () => {
  const p = page(view(on({ levels: { notes: "read" } })));
  await p.load();
  const old = p.srv.view;
  let answer;
  const api = p.box.api;
  p.box.api = (path, o) => (o && o.method ? api(path, o) : new Promise((r) => { answer = () => r(old); }));
  p.run("chanRead()");
  p.srv.next = view(on({ levels: { notes: "answer" } }));
  await p.pick("level:notes", "answer");
  answer();
  await tick();
  assert.strictEqual(p.ctl("level:notes").value, "answer");
});

test("Answer Host sessions too: on asks first with its one sentence, off does not", async () => {
  const p = page(view(on()));
  await p.load();
  const host = () => p.ctl("host");
  host().checked = true;
  await host().fire("change");
  assert.strictEqual(host().checked, false, "not before the answer");
  assert.ok(p.text().includes("Text you send can run commands on this machine with your user's rights. Whoever can use your Telegram can do the same."));
  assert.strictEqual(p.srv.calls.length, 0);
  await p.press("cancel");
  assert.ok(!p.text().includes("run commands"));
  host().checked = true;
  await host().fire("change");
  p.srv.next = view(on({ host_ok: true }));
  await p.press("yes");
  assert.deepStrictEqual(p.srv.calls, [["PUT", "/telegram/host", { on: true }]]);
  assert.strictEqual(host().checked, true);
  host().checked = false;
  p.srv.next = view(on());
  host().fire("change");
  await tick();
  assert.deepStrictEqual(p.srv.calls[1], ["PUT", "/telegram/host", { on: false }]);
  const none = page(view(on(), { projects: [{ name: "a", known: true, may_host: false }] }));
  await none.load();
  assert.strictEqual(none.ctl("host"), undefined, "no project can start a Host session");
});

test("Disconnect and Not me ask in the card and say what to do with the old token, before and after", async () => {
  for (const key of ["disconnect", "notme"]) {
    const p = page(view(on()));
    await p.load();
    await p.press(key);
    assert.strictEqual(p.srv.calls.length, 0);
    assert.strictEqual(p.doc.activeElement, p.ctl("cancel"));
    assert.ok(p.text().includes(model.CHAN_REVOKE));
    p.srv.next = view(chan());
    await p.press("yes");
    assert.deepStrictEqual(p.srv.calls, [["POST", "/telegram/disconnect", {}]]);
    assert.match(p.text(), /Disconnected\. Then send \/revoke to @BotFather/);
    assert.ok(p.ctl("token"));
  }
});

test("pause, resume, test, away; the trouble line is there in every state", async () => {
  const p = page(view(on({ trouble: "Telegram cannot be reached." })));
  await p.load();
  await p.press("test");
  assert.match(p.text(), /Sent\. Look in Telegram\./);
  p.srv.next = view(on({ state: "paused" }));
  await p.press("pause");
  assert.match(p.text(), /Paused\. Nothing is sent and no answer is taken\./);
  assert.strictEqual(p.ctl("test"), undefined);
  p.srv.next = view(on());
  await p.press("resume");
  p.srv.next = view(on(), { away_minutes: 30 });
  await p.pick("away", "30");
  assert.deepStrictEqual(p.srv.calls.map((c) => c[1]), ["/telegram/test", "/telegram/pause", "/telegram/resume", "/away"]);
  assert.deepStrictEqual(p.srv.calls[3], ["PUT", "/away", { minutes: 30 }]);
  for (const state of ["off", "unpaired", "on", "paused", "store"]) {
    const t = page(view(chan({ state, trouble: "Something is wrong." })));
    await t.load();
    assert.match(t.text(), /Something is wrong\./, state);
  }
});

test("a server that does not answer, or has no channels, is said with one button; a later failure keeps the page", async () => {
  const p = page(view(on()));
  const api = p.box.api;
  p.box.api = async () => { throw Object.assign(new Error("not found"), { status: 404 }); };
  await p.load();
  assert.match(p.text(), /This CuliBox has no Telegram\./);
  p.box.api = api;
  await p.press("retry");
  assert.match(p.text(), /Connected to Ada/);
  p.box.api = async () => { throw new TypeError("Failed to fetch"); };
  await p.later(16);
  assert.match(p.text(), /Connected to Ada/);
});

test("what the server sends is text: no markup is ever made of it", () => {
  for (const f of ["channels.js", "channelsmodel.js", "sessionlink.js", "presence.js"]) {
    assert.doesNotMatch(read(f), /innerHTML|outerHTML|insertAdjacentHTML|document\.write|DOMParser|createContextualFragment|\beval\(/, f);
  }
});

test("the page is in Settings: the tab on the phone too, after Credentials, with the hooks that start and stop it", () => {
  const html = read("index.html");
  assert.match(html, /<button type="button" class="t" data-tab="channels" role="tab" aria-selected="false" aria-controls="channels"><svg [^>]*><\/svg>Telegram<\/button>/);
  assert.match(html, /<div class="dbd pad" id="channels" role="tabpanel" hidden>\s*<div class="set-head"><\/div>\s*<div id="channels-body"><\/div>\s*<\/div>/);
  assert.match(html, /<div class="dft" id="foot-channels" hidden>/);
  assert.ok(html.indexOf('data-tab="channels"') > html.indexOf('data-tab="creds"'));
  assert.ok(html.indexOf('href="/channels.css"') > html.indexOf('href="/desktop.css"'));
  for (const f of ["app.css", "phone.css", "channels.css"]) assert.doesNotMatch(read(f), /data-tab="channels"\][^{]*\{[^}]*display: none/, f);
  const shell = read("shell.js");
  assert.match(shell, /name === "channels" && typeof loadChannels === "function"\) loadChannels\(\)/);
  assert.match(shell, /name !== "channels" && typeof channelsLeave === "function"\) channelsLeave\(\)/);
  assert.match(shell, /d\.id === "settings-modal" && typeof channelsLeave === "function"\) channelsLeave\(\)/);
  assert.strictEqual(require("../static/settingshead.js").settingsHeadSpec("channels", {}).desc, model.CHAN_WHAT, "the phone, which has no head, says the same");
});
