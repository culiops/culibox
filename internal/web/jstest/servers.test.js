"use strict";
// servers.js: the Servers block of the sidebar and its polling, against the shared fake DOM and the page's real serversmodel.js. api,
// fetch, the timers, the clock, document.hidden and location are the test's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const read = (f) => fs.readFileSync(path.join(__dirname, "..", "static", f), "utf8");
const KEY = "cbs_" + "aB3d".repeat(7);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setImmediate(r)); };
const row = (id, over) => ({ id, url: `https://${id}.example.com`, key: KEY, name: id, color: "#b45309", added: "2026-12-29T00:00:00Z", ...over });
const answer = (over) => ({ v: 1, name: "prd-3", color: "#b45309", working: 0, waiting: 0, finished: 0, ...over });

function page({ list = [], hash = "", protocol = "https:", envLabel, stored = {}, noStorage = false } = {}) {
  const doc = { hidden: false, ev: {}, activeElement: null };
  doc.createElement = (t) => {
    const n = new Node(t, doc);
    n.addEventListener = (type, fn) => { n.ev = n.ev || {}; (n.ev[type] = n.ev[type] || []).push(fn); };
    return n;
  };
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); };
  const nav = doc.createElement("nav");
  nav.hidden = true;
  doc.getElementById = (id) => (id === "servers" ? nav : null);
  const timers = new Map();
  let nextTimer = 1;
  const p = {
    doc, nav, timers, now: 1_800_000_000_000, list, asked: [], lists: 0,
    // What a server answers: a value to give, or a function of the request.
    reply: () => ({ status: 200, json: answer() }),
    held: null, // an array: requests wait here until the test settles them
    replaced: [],
  };
  const respond = (r) => new Response(r.json === undefined ? r.body || "not JSON" : JSON.stringify(r.json), { status: r.status });
  class FakeDate extends Date { static now() { return p.now; } }
  const box = {
    document: doc, console, Date: FakeDate, URL, Math, JSON, Promise, Map, Set, TextDecoder,
    addEventListener: (type, fn) => { (doc.ev[type] = doc.ev[type] || []).push(fn); },
    location: { hash, pathname: "/", search: "", protocol, origin: protocol + "//pc.example.com" },
    history: { state: { x: 1 }, replaceState: (...a) => p.replaced.push(a) },
    api: async (u) => { assert.strictEqual(u, "/api/servers"); p.lists++; if (p.listFails) throw new Error("down"); return { servers: p.list, corrupt: false, newer: false }; },
    deadlineSignal: (ms) => ({ ms }),
    ...iconStubs(() => new Node("svg", doc)),
    localStorage: {
      getItem: (k) => { if (noStorage) throw new Error("off"); return k in stored ? stored[k] : null; },
      setItem: (k, v) => { if (noStorage) throw new Error("off"); stored[k] = v; },
    },
    fetch: (u, o) => {
      p.asked.push({ u, o });
      if (p.held) return new Promise((resolve, reject) => p.held.push({ resolve: (r) => resolve(respond(r)), reject }));
      const r = p.reply(u, o);
      return r instanceof Error ? Promise.reject(r) : Promise.resolve(respond(r));
    },
    setTimeout: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
    clearTimeout: (id) => { timers.delete(id); },
  };
  box.window = box;
  if (envLabel) { box.__envLabel = envLabel; box.__envColor = "#2f6f9f"; }
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["serversmodel.js", "servers.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  p.box = box;
  // tick: the time of every live timer passes.
  p.tick = async (ms) => {
    for (const [id, t] of [...timers.entries()]) { if (!timers.has(id)) continue; timers.delete(id); p.now += ms === undefined ? t.ms : ms; t.fn(); }
    await flush();
  };
  p.show = async (visible) => { doc.hidden = !visible; for (const fn of doc.ev.visibilitychange || []) fn({}); await flush(); };
  p.start = async () => { box.srvStart(); await flush(); return p; };
  p.rows = () => nav.querySelectorAll(".srv-row");
  p.says = (i) => p.rows()[i].querySelector(".srv-state").textContent;
  p.icons = (i) => p.rows()[i].querySelectorAll("svg").map((e) => e.getAttribute("data-icon"));
  p.name = (i) => p.rows()[i].querySelector(".srv-name").textContent;
  return p;
}

test("no servers: no block, no request, no timer", async () => {
  const p = await page().start();
  assert.strictEqual(p.nav.hidden, true);
  assert.strictEqual(p.asked.length, 0);
  assert.strictEqual(p.timers.size, 0);
});

test("the block: this machine first and no link, then a plain link per server", async () => {
  const p = page({ list: [row("a"), row("b")], envLabel: "home PC" });
  p.reply = (u) => ({ status: 200, json: answer(u.startsWith("https://a.") ? { name: "prd-3", waiting: 1, working: 2 } : { name: "lab", color: "red;x" }) });
  await p.start();
  p.box.srvPaintSelf([{ activity: "working" }, { activity: "working" }]);
  assert.strictEqual(p.nav.hidden, false);
  assert.strictEqual(p.nav.querySelector(".srv-h").textContent, "Servers");
  assert.deepStrictEqual(p.rows().map((r) => r.tag), ["div", "a", "a"]);
  const [self, a, b] = p.rows();
  assert.strictEqual(self.getAttribute("aria-current"), "true");
  assert.strictEqual(self.href, undefined);
  assert.strictEqual(p.name(0), "home PC");
  assert.strictEqual(p.says(0), "2 working");
  assert.strictEqual(self.querySelector(".srv-mach").style.color, "#2f6f9f");
  assert.strictEqual(a.href, "https://a.example.com/");
  assert.strictEqual(a.rel, "noreferrer");
  assert.strictEqual(a.target, undefined, "the same tab");
  assert.strictEqual(p.name(1), "prd-3", "the live name wins over the saved one");
  assert.strictEqual(p.says(1), "1 waiting for you");
  assert.ok(a.classList.contains("is-waiting"));
  assert.strictEqual(p.says(2), "nothing running");
  assert.strictEqual(b.querySelector(".srv-mach").style.color, "", "a colour that is not #rrggbb is grey");
});

test("the person's own name for a server wins over the one it gives, and is cleaned as that is", async () => {
  const p = await page({ list: [row("a", { label: " Paris\u202e " }), row("b", { label: "" })] }).start();
  assert.deepStrictEqual([p.name(1), p.name(2)], ["Paris", "prd-3"]);
  assert.strictEqual(p.rows()[1].title, "Paris");
  const look = p.box.srvLook(p.list[0]);
  assert.deepStrictEqual([look.name, look.own], ["Paris", "prd-3"]);
});

test("this machine without a label, and before the first session list", async () => {
  const p = await page({ list: [row("a")] }).start();
  assert.strictEqual(p.name(0), "This machine");
  assert.strictEqual(p.says(0), "");
  p.box.srvPaintSelf(undefined); // the label came, the list did not
  assert.strictEqual(p.says(0), "");
  p.box.srvPaintSelf([]);
  assert.strictEqual(p.says(0), "nothing running");
});

test("the request: the key in a header, no cookie, no referrer, no redirect, five seconds", async () => {
  const p = await page({ list: [row("a")] }).start();
  const { u, o } = p.asked[0];
  assert.strictEqual(u, "https://a.example.com/api/server-status");
  assert.strictEqual(o.headers.Authorization, "Bearer " + KEY);
  assert.strictEqual(o.credentials, "omit");
  assert.strictEqual(o.cache, "no-store");
  assert.strictEqual(o.redirect, "error");
  assert.strictEqual(o.referrerPolicy, "no-referrer");
  assert.strictEqual(o.signal.ms, 5000);
});

test("srvAsk: an answer, a refusal, none, and one that is not a CuliBox's", async () => {
  const p = page();
  const ask = () => p.box.srvAsk("https://a.example.com", KEY);
  p.reply = () => ({ status: 200, json: answer({ working: 3 }) });
  assert.strictEqual((await ask()).status.working, 3);
  for (const [reply, code] of [[{ status: 401 }, 401], [{ status: 502 }, 502], [new TypeError("Failed to fetch"), 0], [{ status: 200 }, 0], [{ status: 200, json: { hello: 1 } }, 0]]) {
    p.reply = () => reply;
    const r = await ask();
    assert.strictEqual(r.ok, false);
    assert.strictEqual(r.code, code);
  }
});

test("a hidden page asks nothing; shown again it asks at once", async () => {
  const p = page({ list: [row("a")] });
  p.doc.hidden = true;
  await p.start();
  assert.strictEqual(p.asked.length, 0);
  assert.strictEqual(p.timers.size, 0);
  await p.show(true);
  assert.strictEqual(p.asked.length, 1);
  assert.deepStrictEqual([...p.timers.values()].map((t) => t.ms), [10000]);
  await p.show(false);
  assert.strictEqual(p.timers.size, 0, "the timer goes with the page");
  await p.show(true);
  assert.strictEqual(p.asked.length, 2);
  assert.strictEqual(p.timers.size, 1);
});

test("a slow answer never leads to two requests at once", async () => {
  const p = page({ list: [row("a"), row("b")] });
  p.held = [];
  await p.start();
  assert.strictEqual(p.asked.length, 2, "one per server");
  await p.tick();
  await p.show(false);
  await p.show(true);
  await p.show(true);
  assert.strictEqual(p.asked.length, 2, "nothing more while these are out");
  assert.strictEqual(p.timers.size, 0);
  const out = p.held.splice(0);
  out[0].resolve({ status: 200, json: answer({ working: 1 }) });
  await flush();
  assert.strictEqual(p.says(1), "1 working", "a row does not wait for the slowest server");
  assert.strictEqual(p.asked.length, 2);
  out[1].reject(new Error("aborted"));
  await flush();
  assert.strictEqual(p.asked.length, 4, "the page came back during the round, so the next one follows at once");
  assert.strictEqual(p.timers.size, 0, "and it is out: no timer beside it");
});

test("an answer that does not end is cut off after a few KB, and is a miss", async () => {
  const p = page();
  let sent = 0, cancelled = false;
  const body = new ReadableStream({ pull(c) { if (++sent > 64) c.close(); else c.enqueue(new Uint8Array(1024).fill(32)); }, cancel() { cancelled = true; } });
  p.reply = () => ({ status: 200, body });
  assert.strictEqual(JSON.stringify(await p.box.srvAsk("https://a.example.com", KEY)), '{"ok":false,"code":0}');
  assert.ok(sent < 20, sent + " KB were read");
  assert.strictEqual(cancelled, true);
});

test("a server link pasted into an open page loses its key too", async () => {
  const p = await page().start();
  p.box.location.hash = "#server=" + KEY;
  for (const fn of p.doc.ev.hashchange) fn({});
  assert.deepStrictEqual(p.replaced.map((a) => a[2]), ["/"]);
});

test("100 rounds with no answer leave one timer and one request a round", async () => {
  const p = page({ list: [row("a")] });
  p.reply = () => new TypeError("Failed to fetch");
  await p.start();
  for (let i = 0; i < 100; i++) await p.tick();
  assert.strictEqual(p.asked.length, 101);
  assert.strictEqual(p.timers.size, 1);
  assert.strictEqual(p.says(1), "no answer");
});

test("a night without an answer: the row says how long and comes back by itself", async () => {
  const p = page({ list: [row("a")] });
  p.reply = () => ({ status: 200, json: answer({ working: 2 }) });
  await p.start();
  p.reply = () => new TypeError("Failed to fetch");
  await p.tick();
  assert.strictEqual(p.says(1), "2 working", "one miss changes nothing");
  await p.tick();
  assert.strictEqual(p.says(1), "no answer");
  assert.ok(p.rows()[1].classList.contains("is-off"));
  await p.tick(8 * 3600e3);
  assert.strictEqual(p.says(1), "no answer for 8h");
  p.reply = () => ({ status: 200, json: answer({ finished: 1 }) });
  await p.tick();
  assert.strictEqual(p.says(1), "1 finished");
  assert.ok(!p.rows()[1].classList.contains("is-off"));
  assert.strictEqual(p.timers.size, 1);
});

test("a 401 says link removed and stops the asking until the list is read again", async () => {
  const p = page({ list: [row("a")] });
  p.reply = () => ({ status: 401 });
  await p.start();
  assert.strictEqual(p.says(1), "link removed");
  assert.strictEqual(p.timers.size, 0, "nobody left to ask");
  await p.show(false);
  await p.show(true);
  assert.strictEqual(p.asked.length, 1);
  p.reply = () => ({ status: 200, json: answer({ working: 1 }) });
  await p.box.srvReload();
  await flush();
  assert.strictEqual(p.asked.length, 2);
  assert.strictEqual(p.says(1), "1 working");
});

test("an http server on an https page is not asked, and still opens", async () => {
  const p = await page({ list: [row("a", { url: "http://100.64.0.7:9000" })] }).start();
  assert.strictEqual(p.asked.length, 0);
  assert.strictEqual(p.timers.size, 0);
  assert.strictEqual(p.says(1), "state needs https");
  assert.strictEqual(p.rows()[1].href, "http://100.64.0.7:9000/");
  const q = await page({ list: [row("a", { url: "http://100.64.0.7:9000" })], protocol: "http:" }).start();
  assert.strictEqual(q.asked.length, 1);
});

test("a hostile name is text, and the saved name shows while there is no answer", async () => {
  const p = page({ list: [row("a", { name: "<b>x</b>" }), row("b", { name: "" })] });
  p.reply = (u) => (u.startsWith("https://a.") ? { status: 200, json: answer({ name: "<img src=x onerror=1>" }) } : new TypeError("off"));
  await p.start();
  assert.strictEqual(p.name(1), "<img src=x onerror=1>");
  assert.strictEqual(p.nav.querySelector("img"), null);
  assert.strictEqual(p.name(2), "b.example.com", "no name at all: the host");
  p.reply = () => new TypeError("off");
  const q = page({ list: [row("a", { name: "<b>x</b>" })] });
  q.reply = () => new TypeError("off");
  await q.start();
  assert.strictEqual(q.name(1), "<b>x</b>");
  assert.strictEqual(q.nav.querySelector("b"), null);
});

test("rows are updated in place, so the focus stays", async () => {
  const p = await page({ list: [row("a")] }).start();
  const a = p.rows()[1], state = a.querySelector(".srv-state");
  p.reply = () => ({ status: 200, json: answer({ waiting: 2 }) });
  for (let i = 0; i < 3; i++) await p.tick();
  await p.box.srvReload();
  await flush();
  assert.strictEqual(p.rows()[1], a);
  assert.strictEqual(a.querySelector(".srv-state"), state);
  assert.strictEqual(state.textContent, "2 waiting for you");
});

test("srvReload: an added server is asked at once, a removed one is forgotten, the last one takes the block along", async () => {
  const p = await page({ list: [row("a")] }).start();
  p.list = [row("a"), row("b")];
  await p.box.srvReload();
  await flush();
  assert.strictEqual(p.rows().length, 3);
  assert.ok(p.asked.some((x) => x.u.startsWith("https://b.")));
  assert.strictEqual(p.box.srvStateOf("b").code, 200);
  p.list = [];
  await p.box.srvReload();
  await flush();
  assert.strictEqual(p.nav.hidden, true);
  assert.strictEqual(p.timers.size, 0);
  assert.strictEqual(p.box.srvStateOf("a"), null);
});

test("an answer that comes after its server was removed changes nothing", async () => {
  const p = page({ list: [row("a"), row("b")] });
  p.held = [];
  await p.start();
  p.list = [row("b")];
  await p.box.srvReload();
  await flush();
  const out = p.held.splice(0);
  out[0].resolve({ status: 200, json: answer({ waiting: 1 }) });
  out[1].resolve({ status: 200, json: answer({ working: 1 }) });
  await flush();
  assert.strictEqual(p.box.srvStateOf("a"), null);
  assert.strictEqual(p.rows().length, 2);
  assert.strictEqual(p.says(1), "1 working");
});

test("the list could not be read at load: it is read again, once at a time", async () => {
  const p = page({ list: [row("a")] });
  p.listFails = true;
  await p.start();
  assert.strictEqual(p.nav.hidden, true);
  assert.strictEqual(p.timers.size, 1);
  p.listFails = false;
  await p.tick();
  assert.strictEqual(p.rows().length, 2);
  assert.strictEqual(p.lists, 2);
});

test("a link opened as a page: its fragment goes from the address bar; another fragment stays", async () => {
  const p = await page({ hash: "#server=" + KEY }).start();
  assert.deepStrictEqual(p.replaced, [[{ x: 1 }, "", "/"]]);
  for (const hash of ["", "#session=abc", "#servers"]) assert.deepStrictEqual((await page({ hash }).start()).replaced, [], hash);
});

// A browser reads href after the click's own handlers, so the address holds the code for that click only.
const clickOn = (p, el, type = "click", button = type === "click" ? 0 : 1) => { for (const fn of (el.ev && el.ev[type]) || []) fn({ type, button, target: el }); return el.href; };

test("a server just added with a sign-in code: a click opens it signed in, and the code is not in the page at rest", async () => {
  const p = await page({ list: [row("a"), row("b")] }).start();
  const [, a, b] = p.rows();
  const code = "cbl_" + "AB3D".repeat(6) + "XY";
  p.box.srvKeepCode("a", code);
  assert.strictEqual(a.href, "https://a.example.com/");
  assert.strictEqual(clickOn(p, a), "https://a.example.com/login#token=" + code);
  assert.strictEqual(clickOn(p, b), "https://b.example.com/", "the other server's row knows nothing of it");
  for (const [id, t] of [...p.timers]) if (!t.ms) { p.timers.delete(id); t.fn(); }
  assert.strictEqual(a.href, "https://a.example.com/", "and it is gone right after the click");
  assert.strictEqual(clickOn(p, a, "auxclick"), "https://a.example.com/login#token=" + code, "the middle button too");
  for (const [id, t] of [...p.timers]) if (!t.ms) { p.timers.delete(id); t.fn(); }
  assert.strictEqual(clickOn(p, a, "auxclick", 2), "https://a.example.com/", "never for the right button: its menu copies the address");
  assert.strictEqual(p.box.srvLiveCode("a"), code);
});

test("a sign-in code is not used after ten minutes, and an empty one is none", async () => {
  const p = await page({ list: [row("a")] }).start();
  p.box.srvKeepCode("a", "cbl_" + "AB3D".repeat(6) + "XY");
  p.now += 10 * 60e3;
  assert.strictEqual(clickOn(p, p.rows()[1]), "https://a.example.com/");
  assert.strictEqual(p.box.srvLiveCode("a"), "");
  assert.strictEqual(p.box.srvLiveCode("b"), "");
  p.box.srvKeepCode("a", "");
  assert.strictEqual(clickOn(p, p.rows()[1]), "https://a.example.com/");
});

test("each row: the machine's glyph in its colour, and a glyph for its state before the words", async () => {
  const p = page({ list: ["a", "b", "c", "d", "e"].map((id) => row(id)) });
  const say = { a: { waiting: 1 }, b: { working: 2 }, c: { finished: 1 }, d: {} };
  p.reply = (u) => { const id = u[8]; return id === "e" ? { status: 401 } : { status: 200, json: answer(say[id]) }; };
  await p.start();
  p.box.srvPaintSelf([]);
  assert.deepStrictEqual([0, 1, 2, 3, 4, 5].map((i) => p.icons(i)), [
    ["monitor", "circle-check"], ["server", "hand"], ["server", "loader-circle"], ["server", "circle-check"], ["server", "circle-check"], ["server", "ban"],
  ]);
  assert.strictEqual(p.rows()[1].querySelector(".srv-mach").style.color, "#b45309");
  assert.strictEqual(p.rows()[5].querySelector(".srv-mach").style.color, "", "a machine that is gone has no colour");
  p.reply = () => new TypeError("off");
  await p.tick();
  assert.deepStrictEqual(p.icons(1), ["server", "hand"], "one miss changes nothing");
  await p.tick();
  assert.deepStrictEqual(p.icons(1), ["server", "wifi-off"]);
  assert.strictEqual(p.rows()[1].querySelector(".srv-mach").style.color, "");
});

test("a server not asked yet, and an http one on an https page", async () => {
  const p = page({ list: [row("a"), row("h", { url: "http://10.0.0.5:9000" })] });
  p.held = [];
  await p.start();
  assert.deepStrictEqual([p.icons(1), p.icons(2)], [["server"], ["server", "lock"]]);
});

test("an answer that says the same draws nothing anew", async () => {
  const p = await page({ list: [row("a")] }).start();
  const [, glyph] = p.rows()[1].querySelectorAll("svg");
  await p.tick();
  assert.ok(p.rows()[1].querySelectorAll("svg")[1] === glyph);
});

const fold = (p) => { const h = p.nav.querySelector(".srv-h"); return { h, open: h.getAttribute("aria-expanded"), rows: !p.nav.querySelector(".srv-rows").hidden, text: h.textContent.trim(), icon: h.querySelector("svg").getAttribute("data-icon") }; };

test("the head folds the list and opens it again, and the browser remembers", async () => {
  const stored = {};
  const p = await page({ list: [row("a")], stored }).start();
  let f = fold(p);
  assert.deepStrictEqual([f.h.tag, f.h.type, f.open, f.rows, f.text, f.icon], ["button", "button", "true", true, "Servers", "chevron-down"]);
  assert.strictEqual(f.h.getAttribute("aria-controls"), p.nav.querySelector(".srv-rows").id);
  const head = f.h;
  head.click();
  f = fold(p);
  assert.deepStrictEqual([f.open, f.rows, f.text, f.icon], ["false", false, "Servers", "chevron-right"]);
  assert.ok(f.h === head, "the same button, so it keeps the focus");
  const again = await page({ list: [row("a")], stored }).start();
  assert.strictEqual(fold(again).rows, false);
  fold(again).h.click();
  assert.strictEqual(fold(again).rows, true);
  assert.strictEqual(fold(await page({ list: [row("a")], stored }).start()).rows, true);
});

test("folded, the head still says how many agents wait on the other machines, and they are still asked", async () => {
  const p = page({ list: [row("a"), row("b"), row("c")], stored: { "culibox:serversFolded": "1" } });
  p.reply = (u) => ({ status: 200, json: answer({ waiting: { a: 2, b: 1, c: 0 }[u[8]] }) });
  await p.start();
  p.box.srvPaintSelf([{ attention: "block" }]);
  assert.strictEqual(fold(p).text, "Servers3 waiting for you", "this machine's own are in the list below");
  assert.deepStrictEqual(p.nav.querySelector(".srv-sum").querySelectorAll("svg").map((e) => e.getAttribute("data-icon")), ["hand"]);
  p.reply = (u) => (u[8] === "a" ? new TypeError("off") : { status: 200, json: answer({ waiting: u[8] === "b" ? 1 : 0 }) });
  await p.tick();
  await p.tick();
  assert.strictEqual(fold(p).text, "Servers1 waiting for you", "a machine that does not answer is not counted");
  p.list = [row("a"), row("c")];
  await p.box.srvReload();
  await flush();
  assert.strictEqual(fold(p).text, "Servers");
  fold(p).h.click();
  p.reply = () => ({ status: 200, json: answer({ waiting: 1 }) });
  await p.tick();
  assert.strictEqual(fold(p).text, "Servers", "open, the rows say it");
});

test("no storage: the list still folds", async () => {
  const p = await page({ list: [row("a")], noStorage: true }).start();
  fold(p).h.click();
  assert.strictEqual(fold(p).rows, false);
});
