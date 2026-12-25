"use strict";
// A link to one session (sessionlink.js): /#session=<id>, from the address bar or, after a login, from login.html's note.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const { slinkId, SLINK_KEY } = require("../static/sessionlink.js");

// app: the page as it is when the script runs: nothing loaded yet, one timer list the test steps.
function app(hash, kept, over) {
  const timers = [], log = [], store = new Map(kept ? [[SLINK_KEY, kept]] : []);
  const box = {
    console, String, Array, RegExp, Promise,
    location: { hash, pathname: "/", search: "" },
    history: { state: { a: 1 }, replaceState: (s, t, url) => { log.push(["replace", url]); box.location.hash = ""; } },
    sessionStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), removeItem: (k) => { store.delete(k); } },
    addEventListener: (t, f) => { box["on" + t] = f; },
    setTimeout: (f) => { timers.push(f); return timers.length; },
    sessionsLoaded: false, bootRestoreDone: false, lastSessions: [],
    refreshSessions: async () => { log.push(["refresh"]); box.lastSessions = box.lastSessions.slice(); },
    showToast: (m) => log.push(["toast", m]),
    closeDialog: (id) => log.push(["close", id]),
    currentPage: () => "",
    openTerminal: (id, name, opts) => { assert.ok(opts && opts.agent, "its agent is in front: it may wait for an answer the kept shell would cover"); log.push(["open", id, name]); },
  };
  Object.assign(box, over);
  box.window = box;
  const ctx = vm.createContext(box);
  vm.runInContext(read("sessionlink.js"), ctx);
  const step = async () => { for (const f of timers.splice(0)) f(); await new Promise((r) => setImmediate(r)); };
  return { box, log, store, timers, step, did: (what) => log.filter((l) => l[0] === what).map((l) => l.slice(1)) };
}
const ready = (a, sessions) => Object.assign(a.box, { sessionsLoaded: true, bootRestoreDone: true, lastSessions: sessions });

test("a session's id is the server's own rule, escaped once: letters, digits, dot, dash and underscore, 80 at most", () => {
  for (const [hash, id] of [["#session=culibox-12", "culibox-12"], ["#session=12", "12"], ["#session=a.b_c-D", "a.b_c-D"], ["#session=culibox%2D12", "culibox-12"],
    ["#session=" + "a".repeat(80), "a".repeat(80)]]) assert.strictEqual(slinkId(hash), id, hash);
  for (const bad of ["", "#", "#session=", "#session=a/b", "#session=../x", "#session=%2Fx", "#session=culibox%252D12", "#session=%", "#session=1&x=2", "#session=a+b", "session=1",
    "#token=abc", "#session=a%0A", "#session=" + "a".repeat(81), null]) assert.strictEqual(slinkId(bad), "", String(bad));
});

test("the session opens once the list is there and the last layout is back, and the hash is gone at once", async () => {
  const a = app("#session=culibox-12");
  assert.deepStrictEqual(a.did("replace"), [["/"]]);
  await a.step();
  assert.deepStrictEqual(a.did("open"), []);
  a.box.sessionsLoaded = true;
  a.box.lastSessions = [{ id: "culibox-12", name: "fix the alarm" }];
  await a.step();
  assert.deepStrictEqual(a.did("open"), [], "the last layout is not back yet: it would close what is opened now");
  a.box.bootRestoreDone = true;
  await a.step();
  assert.deepStrictEqual(a.did("open"), [["culibox-12", "fix the alarm"]]);
  assert.strictEqual(a.timers.length, 0, "and no clock is left");
});

test("after a login the note is taken once", async () => {
  const a = app("", "culibox-12");
  assert.strictEqual(a.store.size, 0, "taken before anything else can fail");
  assert.deepStrictEqual(a.did("replace"), []);
  ready(a, [{ id: "culibox-12", name: "" }]);
  await a.step();
  assert.deepStrictEqual(a.did("open"), [["culibox-12", "culibox-12"]]);
  const again = app("", "");
  assert.strictEqual(again.timers.length, 0);
  const bad = app("", "culibox%2D12");
  assert.deepStrictEqual([bad.timers.length, bad.store.size], [0, 0], "a note that is no id opens nothing, and is gone too");
});

test("a link pressed while the page is open works too, and Settings, a dialog on a phone, is closed for it", async () => {
  const a = app("");
  ready(a, [{ id: "7", name: "seven" }]);
  a.box.location.hash = "#session=7";
  a.box.onhashchange();
  await a.step();
  assert.deepStrictEqual(a.log.map((l) => l[0]), ["replace", "close", "open"]);
  const desk = app("", "", { currentPage: () => "settings-modal" });
  ready(desk, [{ id: "7", name: "seven" }]);
  desk.box.location.hash = "#session=7";
  desk.box.onhashchange();
  await desk.step();
  assert.deepStrictEqual(desk.did("close"), [], "the desktop page asks before it closes, so openTerminal does it");
});

test("a session newer than the list is found; one that ended or never was says so", async () => {
  const a = app("#session=9", "", { refreshSessions: async () => { a.box.lastSessions = [{ id: "9", name: "new" }]; } });
  ready(a, []);
  await a.step();
  assert.deepStrictEqual(a.did("open"), [["9", "new"]]);

  const gone = app("#session=9");
  ready(gone, [{ id: "8", name: "x" }]);
  await gone.step();
  assert.deepStrictEqual([gone.did("open"), gone.did("toast")], [[], [["That session has ended."]]]);

  const ended = app("#session=9");
  ready(ended, [{ id: "9", name: "x", exited: true }]);
  await ended.step();
  assert.deepStrictEqual([ended.did("open"), ended.did("toast"), ended.did("refresh")], [[], [["That session has ended."]], []]);
});

test("a list that cannot be read is not a session that ended", async () => {
  const a = app("#session=9", "", { refreshSessions: async () => {} });
  ready(a, []);
  await a.step();
  assert.deepStrictEqual(a.did("toast"), [["CuliBox cannot be reached. Open the link again."]]);
});

test("a hash that is no session, and storage that is off, open nothing and break nothing", () => {
  const a = app("#session=../../x");
  assert.deepStrictEqual([a.did("replace"), a.timers.length], [[["/"]], 0]);
  const other = app("#token=abc");
  assert.deepStrictEqual([other.did("replace"), other.timers.length], [[], 0], "another hash is not this script's");
  const off = app("#session=1", "", { sessionStorage: { getItem() { throw new Error("off"); } } });
  assert.strictEqual(off.timers.length, 1);
});

// login.html's script in a vm: it keeps the id and nothing else, and leaves a login token's hash to its own function.
test("the login page keeps the session of the link under the name the app reads, and shows it nowhere", () => {
  const html = read("login.html");
  const src = html.slice(html.lastIndexOf("<script>") + 8, html.lastIndexOf("</script>"));
  const at = src.indexOf("function sessionFromHash()");
  const fn = src.slice(at, src.indexOf("sessionFromHash();", at + 30));
  const kept = (hash) => {
    const set = [];
    vm.runInNewContext(fn.replace(/window\.addEventListener.*\n/, "") + "\nsessionFromHash();", { location: { hash }, sessionStorage: { setItem: (k, v) => set.push([k, v]) } });
    return set;
  };
  assert.deepStrictEqual(kept("#session=culibox-12"), [[SLINK_KEY, "culibox-12"]]);
  assert.deepStrictEqual(kept("#session=culibox%2D12"), [[SLINK_KEY, "culibox-12"]]);
  for (const bad of ["", "#session=", "#session=<b>", "#session=%", "#session=a%2Fb", "#session=" + "a".repeat(81), "#token=abc"]) assert.deepStrictEqual(kept(bad), [], bad);
  assert.doesNotThrow(() => vm.runInNewContext(fn.replace(/window\.addEventListener.*\n/, "") + "\nsessionFromHash();", { location: { hash: "#session=1" } }), "storage off");
});

test("both scripts are in the page, before app.js", () => {
  const html = read("index.html");
  for (const f of ["presence.js", "sessionlink.js"]) assert.ok(html.indexOf('src="/' + f + '"') > 0 && html.indexOf('src="/' + f + '"') < html.indexOf('src="/app.js"'), f);
});
