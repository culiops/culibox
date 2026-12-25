"use strict";
// One personal account, slice 2: the Combine offer on the claude-box row, the run's progress and result line, the New session line
// that points at the offer, and every place that reads a stored account name through default's `aka`. The real scripts run in a vm
// over the shared fake DOM; the server and the timers are stubs that record their calls.
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text, EvNode } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const A = require("../static/accounts.js");
const boxlogin = require("../static/boxlogin.js");
const spawnform = require("../static/spawnform.js");
const spawnpreview = require("../static/spawnpreview.js");
const { importsAccountInherits } = require("../static/importsmodel.js");
const profileview = require("../static/profileview.js");

const OFFER = [
  "Is this you, the same Claude login as default?",
  "Combine them: one account, and /resume on Host finds all your chats.",
  "Boxes will also read your Claude notes about the project they work on.",
  "Claude on Host also reads the notes your boxes write.",
];
const QUESTION = OFFER.join(""); // one paragraph, a line break between the sentences
const RESULT = "Combined. 46 chats moved to ~/.claude. 2 move when their sessions end.";
const COMBINING = "Combining ...";
const LOST = "Combining ... The progress could not be read; trying again.";

const DEFAULT = { name: "default", default: true, provider: "claude", login_state: "logged_in", config_dir: "/h/.claude" };
const BOX = { name: "claude-box", provider: "claude", login_state: "token", token_secret: "ACCT_CLAUDE_BOX_TOKEN", token_saved_at: "2026-12-03T09:30:00Z", config_dir: "/h/.claude-box", combine: "offer" };
const WORK = { name: "work", provider: "claude", login_state: "logged_in", config_dir: "/h/.claude-work" };
const COMBINED = { name: "default", default: true, provider: "claude", login_state: "token", token_secret: "ACCT_CLAUDE_BOX_TOKEN", token_saved_at: "2026-12-03T09:30:00Z", host_login: "usable", config_dir: "/h/.claude", aka: ["claude-box"] };

const tick = () => new Promise((r) => setImmediate(r));
const settle = async () => { for (let i = 0; i < 6; i++) await tick(); };

// One Settings page on the Agent accounts tab. server: { accounts, combine, fail: {"METHOD path": message},
// hang: {"METHOD path": true} (no answer, ever: only the caller's own timeoutMs ends it), hold: {"METHOD path": promise} }.
function page({ asPage = true, server, extra = {} } = {}) {
  const doc = { readyState: "loading", addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const mk = (tag, cls) => { const n = new Node(tag, doc); n.className = cls || ""; return n; };
  const els = {
    "settings-modal": Object.assign(mk("dialog", asPage ? "as-page" : ""), { open: true }),
    accounts: mk("div"), "acct-list": mk("ul"), "acct-err": mk("div"), "acct-note": mk("p"),
  };
  doc.getElementById = (id) => els[id] || null;
  const srv = Object.assign({ accounts: [DEFAULT, BOX], combine: { state: "none" }, fail: {}, hang: {}, hold: {} }, server);
  const calls = [], timers = [], seen = { confirms: 0, profiles: 0, opened: [], scrolled: [] };
  let nextTimer = 0;
  const box = {
    console, Array, Object, Math, Date, JSON, Promise, Map, Set, document: doc, ...iconStubs(() => new Node("svg", doc)),
    renderRateLimitsInto: () => 0,
    storeState: { initialized: true },
    api: async (p, opts) => {
      const key = ((opts && opts.method) || "GET") + " " + p;
      calls.push(key);
      if (srv.hang[key]) {
        return new Promise((_, reject) => {
          if (opts && opts.timeoutMs) box.setTimeout(() => reject(new Error("timed out")), opts.timeoutMs);
        });
      }
      if (srv.hold[key]) await srv.hold[key];
      if (srv.fail[key]) throw new Error(srv.fail[key]);
      if (key === "GET /api/accounts") return JSON.parse(JSON.stringify(srv.accounts));
      if (key === "GET /api/accounts/combine") return JSON.parse(JSON.stringify(srv.combine));
      return null;
    },
    setTimeout: (fn, ms) => { const t = { id: ++nextTimer, fn, ms }; timers.push(t); return t.id; },
    clearTimeout: (id) => { const i = timers.findIndex((t) => t.id === id); if (i >= 0) timers.splice(i, 1); },
    askConfirm: async () => { seen.confirms++; return true; },
    refreshProfilesQuiet: async () => { seen.profiles++; },
    openSettings: (tab) => { seen.opened.push(tab); },
    shScroll: (el, block) => { seen.scrolled.push([el, block]); },
    boxLoginMount: () => {},
    ...extra,
  };
  vm.createContext(box);
  vm.runInContext(read("accounts.js"), box, { filename: "accounts.js" });
  const rows = () => els["acct-list"].children;
  const row = (name) => rows().find((li) => li.querySelector("b").textContent === name);
  const fire = async () => { const t = timers.shift(); assert.ok(t, "a timer is waiting"); await t.fn(); await settle(); };
  return { box, els, srv, calls, timers, seen, rows, row, fire };
}
const all = (n, sel) => Array.from(n.querySelectorAll(sel));
const labels = (n) => all(n, "button").map((b) => b.textContent);
const texts = (n, sel) => all(n, sel).map((e) => e.textContent);
const button = (n, label) => all(n, "button").find((b) => b.textContent === label);
const controls = (n) => all(n, "button").concat(all(n, "input"));
const hasText = (n, s) => all(n, "p").some((p) => p.textContent === s);
const posts = (p) => p.calls.filter((c) => c.startsWith("POST "));

// The question is one p.hint: its four sentences in the design's order, a <br> between them.
function assertQuestion(p) {
  assert.deepEqual([p.tag, p.className, p.textContent], ["p", "hint", QUESTION]);
  assert.deepEqual(p.children.map((c) => (c.tag === "br" ? "br" : c.textContent)), [OFFER[0], "br", OFFER[1], "br", OFFER[2], "br", OFFER[3]]);
}

// --- the sign-in check of default that outlives the list's wait ---------------------------------------------------------------

const USABLE = "Host: your Claude login";
const ENDED = "Host: box token (your login has ended)";
const PLAIN = { ...COMBINED, aka: undefined, token_secret: "ACCT_DEFAULT_TOKEN" };
const hostPart = (p) => all(p.row("default"), ".acct-token-state").find((e) => e.dataset.part === "host");
const hostWords = (p) => hostPart(p).textContent;

test("a login check still running: the row shows the last answer, asks again and corrects itself, then stops", async () => {
  const p = page({ server: { accounts: [{ ...PLAIN, host_login_checking: true }] } });
  await p.box.loadAccounts();
  assert.equal(hostWords(p), USABLE);
  assert.deepEqual(p.timers.map((t) => t.ms), [1500]);
  const row = p.row("default");
  await p.fire();
  assert.equal(p.timers.length, 1, "still running: one more wait");
  p.srv.accounts = [{ ...PLAIN, host_login: "ended" }];
  await p.fire();
  assert.equal(hostWords(p), ENDED);
  assert.ok(p.row("default") === row, "the row is the same one: focus and a half pasted token stay");
  assert.equal(p.timers.length, 0, "the answer is in: no more asking");
  assert.equal(p.calls.filter((c) => c === "GET /api/accounts").length, 3);
});

test("Use my login again: it comes and goes with the answer about the login, and one press takes the login back", async () => {
  const ASIDE = "Host: box token (your login was refused)";
  const p = page({ server: { accounts: [{ ...PLAIN, host_login_checking: true }] } });
  await p.box.loadAccounts();
  const own = () => all(p.row("default"), "button").filter((b) => b.textContent === "Use my login again");
  assert.equal(own().length, 0);
  p.srv.accounts = [{ ...PLAIN, host_login: "aside", host_login_checking: true }];
  await p.fire();
  await p.fire();
  assert.equal(hostWords(p), ASIDE);
  assert.equal(own().length, 1, "drawn once, however often the list is read");
  p.srv.fail["POST /api/accounts/default/use-own-login"] = "CuliBox could not record this change";
  await own()[0].onclick();
  assert.equal(p.els["acct-err"].textContent, "Could not change the login: CuliBox could not record this change");
  assert.equal(own()[0].disabled, false);
  assert.equal(hostWords(p), ASIDE);
  p.srv.fail = {};
  p.srv.accounts = [{ ...PLAIN, host_login: "usable" }];
  await own()[0].onclick();
  assert.equal(p.calls.filter((c) => c === "POST /api/accounts/default/use-own-login").length, 2);
  assert.equal(hostWords(p), USABLE);
  assert.equal(own().length, 0);
  assert.equal(p.els["acct-note"].textContent, "New Host sessions sign in with your Claude login again.");
});

test("a check that never gives an answer is asked about 8 times, and again only when the page is read anew", async () => {
  const p = page({ server: { accounts: [{ ...PLAIN, host_login: "unknown", host_login_checking: true }] } });
  await p.box.loadAccounts();
  for (let i = 0; i < 8; i++) await p.fire();
  assert.equal(p.timers.length, 0);
  assert.equal(p.calls.filter((c) => c === "GET /api/accounts").length, 9);
  await p.box.loadAccounts();
  assert.equal(p.timers.length, 1);
});

test("a failed read in between is one of the times, not the end", async () => {
  const p = page({ server: { accounts: [{ ...PLAIN, host_login_checking: true }] } });
  await p.box.loadAccounts();
  p.srv.fail["GET /api/accounts"] = "down";
  await p.fire();
  assert.equal(hostWords(p), USABLE);
  assert.equal(p.timers.length, 1);
});

test("leaving Agent accounts stops the asking, and an answer on its way starts nothing", async () => {
  const p = page({ server: { accounts: [{ ...PLAIN, host_login_checking: true }] } });
  await p.box.loadAccounts();
  p.box.acctLeave();
  assert.equal(p.timers.length, 0);

  let let_go;
  await p.box.loadAccounts();
  p.srv.hold["GET /api/accounts"] = new Promise((r) => { let_go = r; });
  const t = p.timers.shift();
  const out = t.fn();
  p.box.acctLeave();
  let_go();
  await out;
  await settle();
  assert.equal(p.timers.length, 0);
});

test("New session's hint is painted again when the check ends, and closing it stops the asking", async () => {
  let paints = 0;
  const p = page({ server: { accounts: [{ ...PLAIN, login_state: "token_locked", host_login_checking: true }] }, extra: { paintSpawnAcctHint: () => { paints++; } } });
  p.els["settings-modal"].open = false;
  const spawn = p.els["spawn-modal"] = Object.assign(new Node("dialog", p.box.document), { open: true });
  await p.box.fetchAccounts();
  p.box.acctLoginWatch();
  p.srv.accounts = [{ ...PLAIN, login_state: "token_locked", host_login: "ended", host_login_checking: true }];
  await p.fire();
  assert.equal(paints, 1);
  assert.equal(vm.runInContext("accountsCache[0].host_login", p.box), "ended");
  spawn.open = false;
  const asked = p.calls.length;
  await p.fire();
  assert.equal(p.calls.length, asked, "closed: nothing is asked");
  assert.equal(p.timers.length, 0);
});

test("Cancel of an open Replace form draws the answer that came meanwhile", async () => {
  let mounted = null;
  const p = page({ server: { accounts: [{ ...PLAIN, host_login_checking: true }] }, extra: { BOX_LOGIN_PROFILE: "claude", boxLoginMount: (host, opts) => { host.replaceChildren(); mounted = opts; } } });
  await p.box.loadAccounts();
  button(p.row("default"), "Replace").click();
  p.srv.accounts = [{ ...PLAIN, host_login: "ended" }];
  await p.fire();
  assert.equal(hostPart(p), undefined, "the form is left alone");
  mounted.onCancel();
  assert.equal(hostWords(p), ENDED);
});

test("an accounts answer that lands after a later one is dropped", async () => {
  const p = page({ server: { accounts: [DEFAULT] } });
  let late;
  p.srv.hold["GET /api/accounts"] = new Promise((r) => { late = r; });
  const first = p.box.fetchAccounts();
  p.srv.hold = {};
  p.srv.accounts = [DEFAULT, WORK];
  await p.box.fetchAccounts();
  p.srv.accounts = [DEFAULT];
  late();
  assert.equal(await first, true);
  assert.equal(vm.runInContext("accountsCache.length", p.box), 2);
});

// --- the offer -------------------------------------------------------------------------------------------------------------

test("the claude-box row carries the offer, its words and its two buttons, on the desktop page and the phone", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage, server: { accounts: [DEFAULT, BOX, WORK] } });
    await p.box.loadAccounts();
    const li = p.row("claude-box");
    const said = li.children.filter((c) => c.textContent === QUESTION);
    assert.equal(said.length, 1, "one block, not three paragraphs");
    assertQuestion(said[0]);
    const answers = li.children[li.children.indexOf(said[0]) + 1];
    assert.equal(answers.className, "acct-token");
    assert.deepEqual(labels(answers), ["Combine", "Keep separate"]);
    for (const b of all(answers, "button")) assert.equal(b.className, "btn", "the neighbours' size, no second primary");
    const before = li.children[li.children.indexOf(said[0]) - 1];
    assert.ok(before.querySelector(".acct-token-state"), "the question follows the token line");
    assert.equal(li.querySelector(".acct-token-state").textContent, "token for boxes, saved 3 Dec");
    assert.ok(!labels(li).includes("Combine with default"));
    for (const name of ["default", "work"]) {
      assert.ok(!hasText(p.row(name), QUESTION) && !labels(p.row(name)).includes("Combine"), "no offer on " + name);
      assert.ok(!labels(p.row(name)).includes("Combine with default"));
    }
  }
});

test("the offer row keeps what keeps a saved token from being used", async () => {
  const p = page({ server: { accounts: [DEFAULT, { ...BOX, login_state: "token_locked" }] } });
  await p.box.loadAccounts();
  assert.equal(p.row("claude-box").querySelector(".acct-token-state").textContent, "token for boxes, saved 3 Dec · unlock the store to start sessions");
});

test("after Keep separate the row keeps Combine with default, on the desktop page and the phone, and no offer", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage, server: { accounts: [DEFAULT, { ...BOX, combine: "separate" }] } });
    await p.box.loadAccounts();
    const li = p.row("claude-box");
    assert.ok(!hasText(li, QUESTION) && !labels(li).includes("Keep separate"));
    assert.equal(li.querySelector(".acct-token-state").textContent, "Token saved 2026-12-03");
    const actions = li.children.find((c) => c.className === "acct-actions");
    assert.ok(labels(actions).includes("Combine with default"), "beside the row's other actions");
  }
});

// The row's last two children, when the question is open under the row: its paragraph and its answers.
const question = (li) => li.children.slice(-2);

test("Combine with default does not combine at one tap: it opens the question under the row and moves focus there", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage, server: { accounts: [DEFAULT, { ...BOX, combine: "separate" }] } });
    await p.box.loadAccounts();
    const li = p.row("claude-box");
    const opener = button(li, "Combine with default");
    const closed = li.children.length;
    opener.onclick();
    assert.deepEqual(posts(p), [], "nothing is sent yet");
    assert.equal(li.children.length, closed + 2);
    const [one, answers] = question(li);
    assertQuestion(one);
    assert.equal(answers.className, "acct-token");
    assert.deepEqual(labels(answers), ["Combine", "Keep separate"]);
    assert.equal(p.box.document.activeElement, one, "focus on the start of the question, never on [Combine]");
    assert.equal(one.getAttribute("tabindex"), "-1");

    p.box.document.activeElement = null;
    opener.onclick();
    assert.equal(li.children.length, closed + 2, "one question, however often it is asked for");
    assert.equal(p.box.document.activeElement, one);

    const sent = p.calls.length;
    await button(answers, "Keep separate").onclick();
    assert.equal(p.calls.length, sent, "already separate: no request");
    assert.equal(li.children.length, closed);
    assert.ok(!hasText(li, QUESTION));
    assert.equal(p.box.document.activeElement, opener, "focus back where it came from");
  }
});

test("[Combine] in the reopened question runs it, once, with the row's progress", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage, server: { accounts: [DEFAULT, { ...BOX, combine: "separate" }] } });
    await p.box.loadAccounts();
    button(p.row("claude-box"), "Combine with default").onclick();
    await button(p.row("claude-box"), "Combine").onclick();
    await settle();
    assert.deepEqual(posts(p), ["POST /api/accounts/claude-box/combine"]);
    assert.equal(p.seen.confirms, 0, "no dialog on top of the question");
    const li = p.row("claude-box");
    assert.ok(hasText(li, COMBINING));
    for (const c of controls(li)) assert.equal(c.disabled, true, "off: " + c.textContent);
    assert.equal(p.timers.length, 1);
  }
});

test("Keep separate posts, reads the list again, and a refusal is shown in the server's words", async () => {
  const p = page();
  await p.box.loadAccounts();
  p.srv.accounts = [DEFAULT, { ...BOX, combine: "separate" }];
  await button(p.row("claude-box"), "Keep separate").onclick();
  assert.deepEqual(posts(p), ["POST /api/accounts/claude-box/keep-separate"]);
  assert.ok(!hasText(p.row("claude-box"), QUESTION));
  assert.equal(p.els["acct-err"].textContent, "");

  const bad = page({ server: { fail: { "POST /api/accounts/claude-box/keep-separate": "audit log is not writable" } } });
  await bad.box.loadAccounts();
  await button(bad.row("claude-box"), "Keep separate").onclick();
  assert.equal(bad.els["acct-err"].textContent, "Keep separate failed: audit log is not writable");
});

// --- the run ---------------------------------------------------------------------------------------------------------------

test("Combine is one click: progress on the row, buttons off, a poll every 1 to 2 s until the run ends", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage });
    await p.box.loadAccounts();
    await button(p.row("claude-box"), "Combine").onclick();
    await settle();
    assert.equal(p.seen.confirms, 0, "the block is the question");
    assert.deepEqual(posts(p), ["POST /api/accounts/claude-box/combine"]);
    let li = p.row("claude-box");
    assert.ok(hasText(li, COMBINING), "progress line on the row");
    assert.ok(controls(li).length >= 3);
    for (const c of controls(li)) assert.equal(c.disabled, true, "off: " + c.textContent);
    assert.equal(p.timers.length, 1);
    assert.ok(p.timers[0].ms >= 1000 && p.timers[0].ms <= 2000, "every 1 to 2 s");

    p.srv.combine = { state: "running" };
    p.srv.accounts = [COMBINED];
    await p.fire();
    assert.equal(p.timers.length, 1, "still running: one next poll");
    assert.equal(p.seen.profiles, 0);

    p.srv.combine = { state: "done", result: { chats: 46, waiting: 0, taken: [], kept_aside: [] }, line: "Combined. 46 chats moved to ~/.claude." };
    await p.fire();
    assert.equal(p.timers.length, 0, "no timer left behind");
    assert.equal(p.seen.profiles, 1, "the profile list is read again");
    assert.equal(p.row("claude-box"), undefined, "the accounts are read again");
    li = p.row("default");
    assert.ok(hasText(li, "Combined. 46 chats moved to ~/.claude."), "this page ran it, so its line shows with nothing left");
    assert.ok(!hasText(li, COMBINING));
    for (const c of controls(li)) assert.equal(c.disabled, false);
  }
});

test("a failed poll says so, claims no end and tries again", async () => {
  const p = page();
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  p.srv.fail["GET /api/accounts/combine"] = "no answer";
  await p.fire();
  const li = p.row("claude-box");
  assert.ok(hasText(li, LOST));
  assert.equal(button(li, "Combine").disabled, true);
  assert.equal(p.timers.length, 1);
  assert.equal(p.seen.profiles, 0);
  delete p.srv.fail["GET /api/accounts/combine"];
  p.srv.combine = { state: "running" };
  await p.fire();
  assert.ok(hasText(p.row("claude-box"), COMBINING), "the plain line goes once an answer comes");
  assert.equal(p.timers.length, 1);
});

test("leaving the page stops the poll; an answer still on its way does nothing", async () => {
  const p = page();
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  assert.equal(p.timers.length, 1);
  p.box.acctLeave();
  assert.equal(p.timers.length, 0);

  // The answer lands after the page was left.
  const q = page();
  await q.box.loadAccounts();
  await button(q.row("claude-box"), "Combine").onclick();
  q.srv.combine = { state: "running" };
  const t = q.timers.shift();
  const going = t.fn();
  q.box.acctLeave();
  await going;
  await settle();
  assert.equal(q.timers.length, 0);

  // Hidden without a leave call: the tick asks nothing and stops.
  const h = page();
  await h.box.loadAccounts();
  await button(h.row("claude-box"), "Combine").onclick();
  h.els.accounts.hidden = true;
  const before = h.calls.length;
  await h.fire();
  assert.equal(h.calls.length, before);
  assert.equal(h.timers.length, 0);
});

test("the page opened while a run goes shows it on the default row and polls, and reads the profiles when it has ended", async () => {
  const p = page({ server: { accounts: [COMBINED], combine: { state: "running" } } });
  await p.box.loadAccounts();
  const li = p.row("default");
  assert.ok(hasText(li, COMBINING));
  for (const c of controls(li)) assert.equal(c.disabled, true);
  assert.equal(p.timers.length, 1);
  await p.box.loadAccounts();
  assert.equal(p.timers.length, 1, "one loop, however often the list is read");
  // Left mid-run and opened again after it ended.
  p.box.acctLeave();
  p.srv.combine = { state: "done", result: { taken: [], kept_aside: [] }, line: "Combined." };
  await p.box.loadAccounts();
  assert.equal(p.seen.profiles, 1);
  assert.equal(p.timers.length, 0);
});

test("a refused Combine shows the server's words, gives the buttons back and starts no poll", async () => {
  const p = page({ server: { fail: { "POST /api/accounts/claude-box/combine": "a combine is already going" } } });
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  await settle();
  assert.equal(p.els["acct-err"].textContent, "Combine failed: a combine is already going");
  assert.equal(button(p.row("claude-box"), "Combine").disabled, false);
  assert.ok(!hasText(p.row("claude-box"), COMBINING));
  assert.equal(p.timers.length, 0);
});

test("the result line sits on the default row only while chats wait or something was left; it is the server's text", async () => {
  const clean = { chats: 46, waiting: 0, taken: [], kept_aside: [] };
  const cases = [
    ["waiting", { state: "waiting", result: { ...clean, waiting: 2 }, line: RESULT }, true],
    ["done, a name was taken", { state: "done", result: { ...clean, taken: ["a.jsonl"] }, line: RESULT }, true],
    ["done, a kept folder stayed", { state: "done", result: { ...clean, kept_aside: ["/w/x"] }, line: RESULT }, true],
    ["done, nothing left", { state: "done", result: clean, line: RESULT }, false],
    ["done, no lists at all", { state: "done", result: { chats: 1 }, line: RESULT }, false],
    ["none", { state: "none" }, false],
  ];
  for (const [name, combine, shown] of cases) {
    for (const asPage of [true, false]) {
      const p = page({ asPage, server: { accounts: [COMBINED, WORK], combine } });
      await p.box.loadAccounts();
      assert.equal(hasText(p.row("default"), RESULT), shown, name);
      assert.ok(!hasText(p.row("work"), RESULT));
      assert.equal(p.timers.length, 0, "nothing runs, nothing polls");
    }
  }
});

test("that Combine turned the tick off is said after a reload too, until the tick is on again", async () => {
  const combine = { state: "done", result: { chats: 46, waiting: 0, inherit_off: true }, line: RESULT };
  const p = page({ server: { accounts: [{ ...COMBINED, inherit_personal: false }], combine } });
  await p.box.loadAccounts();
  assert.ok(hasText(p.row("default"), RESULT), "a fresh page");
  p.box.acctLeave();
  await p.box.loadAccounts();
  assert.ok(hasText(p.row("default"), RESULT), "back on the tab");
  p.srv.accounts = [{ ...COMBINED, inherit_personal: true }];
  await p.box.loadAccounts();
  assert.ok(!hasText(p.row("default"), RESULT), "the person turned it on");
});

test("the result line is shown as text, never as markup", async () => {
  const line = "Combined. <b>1</b> chat moved to ~/.claude.";
  const p = page({ server: { accounts: [COMBINED], combine: { state: "waiting", result: {}, line } } });
  await p.box.loadAccounts();
  const el = all(p.row("default"), "p").find((n) => n.textContent === line);
  assert.ok(el);
  assert.equal(el.children.length, 0);
});

test("the run is asked about only when there is something to combine or something combined", async () => {
  const p = page({ server: { accounts: [DEFAULT, WORK] } });
  await p.box.loadAccounts();
  assert.deepEqual(p.calls, ["GET /api/accounts"]);
});

test("acctOpenRow opens Agent accounts and scrolls to that row once, when the list is drawn", async () => {
  const p = page({ server: { accounts: [DEFAULT, BOX, WORK] } });
  p.box.acctOpenRow("claude-box");
  assert.deepEqual(p.seen.opened, ["accounts"]);
  await p.box.loadAccounts();
  assert.equal(p.seen.scrolled.length, 1);
  assert.equal(p.seen.scrolled[0][0], p.row("claude-box"));
  assert.equal(p.seen.scrolled[0][1], "center");
  await p.box.loadAccounts();
  assert.equal(p.seen.scrolled.length, 1, "once");
});

// shell.js's own selectSettingsTab and initDialogs, over this page.
function withShell(p) {
  const shell = read("shell.js");
  const fn = (name) => {
    const at = shell.indexOf("function " + name + "(");
    return shell.slice(at, shell.indexOf("\n}\n", at) + 3);
  };
  const doc = p.box.document;
  const dialog = (id) => { const d = new EvNode("dialog", doc); d.id = id; return d; };
  const settings = dialog("settings-modal"), other = dialog("spawn-modal");
  doc.querySelectorAll = (sel) => (sel === "dialog" ? [settings, other] : []);
  Object.assign(p.box, { setDialogError: () => {}, focusTerminal: () => {} });
  p.els["settings-modal"].classList.toggle = () => {};
  vm.runInContext(fn("selectSettingsTab") + "\n" + fn("initDialogs") + "\ninitDialogs();", p.box);
  return { settings, other };
}

test("another Settings tab, or Settings closing, stops the poll; the accounts tab and another dialog do not", async () => {
  const p = page({ server: { accounts: [COMBINED], combine: { state: "running" } } });
  const { settings, other } = withShell(p);
  await p.box.loadAccounts();
  assert.equal(p.timers.length, 1);
  p.box.selectSettingsTab("accounts");
  await settle();
  other.dispatchEvent({ type: "close" });
  assert.equal(p.timers.length, 1);
  p.box.selectSettingsTab("tokens");
  assert.equal(p.timers.length, 0, "another tab");
  await p.box.loadAccounts();
  assert.equal(p.timers.length, 1);
  settings.dispatchEvent({ type: "close" });
  assert.equal(p.timers.length, 0, "Settings closed");
});

test("the status request has a 10 s deadline: one that never answers is a failed poll, and the loop goes on", async () => {
  const p = page();
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  p.srv.hang["GET /api/accounts/combine"] = true;
  const poll = p.timers.shift();
  const going = poll.fn();
  await settle();
  assert.deepEqual(p.timers.map((t) => t.ms), [10000], "the request's own deadline");
  p.timers.shift().fn();
  await going;
  await settle();
  assert.ok(hasText(p.row("claude-box"), LOST));
  assert.deepEqual(p.timers.map((t) => t.ms), [1500]);
});

// --- a daemon that does not answer ------------------------------------------------------------------------------------------

const DOWN = { "POST /api/accounts/claude-box/combine": "Failed to fetch", "GET /api/accounts": "Failed to fetch", "GET /api/accounts/combine": "Failed to fetch" };

test("Combine with the daemon down: the buttons come back, nothing claims a run", async () => {
  for (const asPage of [true, false]) {
    const p = page({ asPage });
    await p.box.loadAccounts();
    Object.assign(p.srv.fail, DOWN);
    await button(p.row("claude-box"), "Combine").onclick();
    await settle();
    const li = p.row("claude-box");
    assert.equal(button(li, "Combine").disabled, false);
    assert.equal(button(li, "Keep separate").disabled, false);
    assert.ok(!hasText(li, COMBINING));
    assert.equal(p.timers.length, 0);
    assert.equal(p.els["acct-err"].textContent, "Combine failed: Failed to fetch");
  }
});

test("back on the tab mid-run with the daemon down: the line says so and the poll goes on until it answers", async () => {
  const p = page({ server: { accounts: [COMBINED], combine: { state: "running" } } });
  await p.box.loadAccounts();
  p.box.acctLeave();
  Object.assign(p.srv.fail, DOWN);
  await p.box.loadAccounts();
  assert.equal(p.timers.length, 1, "polling again");
  assert.ok(hasText(p.row("default"), LOST));
  await p.fire();
  assert.equal(p.timers.length, 1);
  p.srv.fail = {};
  p.srv.combine = { state: "done", result: {}, line: "Combined." };
  await p.fire();
  assert.equal(p.timers.length, 0);
  for (const c of controls(p.row("default"))) assert.equal(c.disabled, false);
});

test("a run that ends while the accounts cannot be read leaves no dead row", async () => {
  const p = page();
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  p.srv.combine = { state: "done", result: {}, line: "Combined." };
  p.srv.fail["GET /api/accounts"] = "Failed to fetch";
  await p.fire();
  const li = p.row("claude-box");
  assert.ok(!hasText(li, COMBINING));
  for (const c of controls(li)) assert.equal(c.disabled, false);
  assert.equal(p.timers.length, 0);
});

test("another tab's run, or a lost 202: no 'Combine failed' over a live run", async () => {
  const p = page({ server: { fail: { "POST /api/accounts/claude-box/combine": "a combine is already going" } } });
  await p.box.loadAccounts();
  p.srv.accounts = [COMBINED];
  p.srv.combine = { state: "running" };
  await button(p.row("claude-box"), "Combine").onclick();
  await settle();
  assert.equal(p.els["acct-err"].textContent, "");
  assert.ok(hasText(p.row("default"), COMBINING));
  assert.equal(p.timers.length, 1);
});

test("a lost 202 whose run has already gone through shows its result, not an error", async () => {
  for (const state of ["done", "waiting"]) {
    const p = page({ server: { fail: { "POST /api/accounts/claude-box/combine": "Failed to fetch" } } });
    await p.box.loadAccounts();
    p.srv.accounts = [COMBINED];
    p.srv.combine = { state, result: {}, line: "Combined." };
    await button(p.row("claude-box"), "Combine").onclick();
    await settle();
    assert.equal(p.els["acct-err"].textContent, "", state);
    assert.ok(hasText(p.row("default"), "Combined."), state);
    assert.equal(p.seen.profiles, 1, state);
  }
});

test("a first read that fails on a combined install counts as lost: a run may be going", async () => {
  const p = page({ server: { accounts: [COMBINED], fail: { "GET /api/accounts/combine": "no answer" } } });
  await p.box.loadAccounts();
  assert.ok(hasText(p.row("default"), LOST));
  for (const c of controls(p.row("default"))) assert.equal(c.disabled, true);
  assert.equal(p.timers.length, 1);
  p.srv.fail = {};
  await p.fire();
  assert.ok(!hasText(p.row("default"), LOST) && !hasText(p.row("default"), COMBINING), "none: there was no run");
  for (const c of controls(p.row("default"))) assert.equal(c.disabled, false);
  assert.equal(p.timers.length, 0);
});

test("a first read that fails on an install that is not combined claims no run", async () => {
  const p = page({ server: { fail: { "GET /api/accounts/combine": "no answer" } } });
  await p.box.loadAccounts();
  assert.ok(!hasText(p.row("claude-box"), LOST));
  assert.equal(button(p.row("claude-box"), "Combine").disabled, false);
  assert.equal(p.timers.length, 0);
});

// --- what a run leaves alone, and where the focus goes ----------------------------------------------------------------------

// The sidebar's Store locked row is next to this page, and its unlock changes what the rows say.
test("an unlock in the sidebar redraws the rows, not one whose token field is open", async () => {
  const locked = { ...PLAIN, host_login: "ended", login_state: "token_locked" };
  const field = { BOX_LOGIN_PROFILE: "", boxLoginMount: (host) => { const i = p.box.document.createElement("input"); i.type = "password"; host.append(i); } };
  const p = page({ server: { accounts: [locked, WORK] }, extra: field });
  await p.box.loadAccounts();
  button(p.row("work"), "Paste a setup-token (for boxes)").onclick();
  assert.match(p.row("default").textContent, /unlock the store to start sessions/);
  const input = all(p.row("work"), "input").find((i) => i.type === "password");
  input.value = "half";
  p.srv.accounts = [{ ...locked, login_state: "token" }, p.srv.accounts[1]];
  await p.box.acctStoreUnlocked();
  assert.doesNotMatch(p.row("default").textContent, /store/);
  assert.equal(hostWords(p), ENDED);
  assert.ok(all(p.row("work"), "input").includes(input));
  const reads = p.calls.length;
  p.els.accounts.hidden = true;
  await p.box.acctStoreUnlocked();
  assert.equal(p.calls.length, reads, "another page is open: nothing to redraw");
});

test("a token half pasted in another row, and the focus there, live through the start and the end of a run", async () => {
  const p = page({ asPage: false, server: { accounts: [DEFAULT, BOX, WORK] } });
  await p.box.loadAccounts();
  const work = p.row("work");
  const input = all(work, "input").find((i) => i.type === "password");
  input.value = "half";
  await button(p.row("claude-box"), "Combine").onclick();
  assert.equal(p.row("work"), work, "not drawn again at the start");
  input.focus();
  p.srv.accounts = [COMBINED, WORK];
  p.srv.combine = { state: "done", result: {}, line: "Combined." };
  await p.fire();
  assert.equal(p.row("work"), work, "nor at the end");
  assert.equal(input.value, "half");
  assert.equal(p.box.document.activeElement, input);
  assert.deepEqual(p.rows().map((li) => li.querySelector("b").textContent), ["default", "work"], "claude-box's row is gone");
  assert.ok(hasText(p.row("default"), "Combined."));
});

test("Combine puts the focus on the progress line, and the end of the run on the default row", async () => {
  const p = page();
  await p.box.loadAccounts();
  await button(p.row("claude-box"), "Combine").onclick();
  const line = all(p.row("claude-box"), "p").find((n) => n.textContent === COMBINING);
  assert.equal(p.box.document.activeElement, line);
  assert.equal(line.getAttribute("tabindex"), "-1");
  p.srv.accounts = [COMBINED];
  p.srv.combine = { state: "done", result: {}, line: "Combined." };
  await p.fire();
  assert.equal(p.box.document.activeElement, p.row("default"));
  assert.equal(p.row("default").getAttribute("tabindex"), "-1");
});

test("Keep separate is off while its request is out, then the focus is on the row", async () => {
  for (const failing of [false, true]) {
    const p = page({ server: { accounts: [DEFAULT, BOX, WORK] } });
    await p.box.loadAccounts();
    const work = p.row("work");
    let answer;
    p.srv.hold["POST /api/accounts/claude-box/keep-separate"] = new Promise((r) => { answer = r; });
    if (failing) p.srv.fail["POST /api/accounts/claude-box/keep-separate"] = "no";
    else p.srv.accounts = [DEFAULT, { ...BOX, combine: "separate" }, WORK];
    const keep = button(p.row("claude-box"), "Keep separate");
    const going = keep.onclick();
    assert.equal(keep.disabled, true);
    answer();
    await going;
    assert.equal(p.box.document.activeElement, p.row("claude-box"));
    assert.equal(p.row("claude-box").getAttribute("tabindex"), "-1");
    assert.equal(p.row("work"), work, "other rows are left alone");
    if (failing) assert.equal(button(p.row("claude-box"), "Keep separate").disabled, false);
    assert.equal(p.els["acct-err"].textContent, failing ? "Keep separate failed: no" : "");
  }
});

// --- New session -----------------------------------------------------------------------------------------------------------

const claude = { name: "claude", claude: true, box_claude_credential: "no" };
const host = { runtime: "host" };
const hint = (o) => spawnpreview.spawnAcctHint({ profile: claude, chosen: "claude-box", accounts: [DEFAULT, BOX], where: host, ...o });
const LINE = "Chats you had outside CuliBox are not listed here.";

test("New session: the line is said only on Host, for claude-box, while the offer is unanswered", () => {
  assert.deepEqual(hint(), { kind: "combine", account: "claude-box", text: LINE });
  assert.deepEqual(hint({ where: {} }), { kind: "combine", account: "claude-box", text: LINE }, "no box on this machine is Host too");
  assert.equal(hint({ where: { runtime: "box" } }), null, "a box");
  assert.equal(hint({ chosen: "default" }), null);
  assert.equal(hint({ accounts: [DEFAULT, { ...BOX, combine: "separate" }] }), null, "answered");
  assert.equal(hint({ accounts: [DEFAULT, { ...BOX, combine: undefined }] }), null);
  assert.equal(hint({ profile: { name: "sh" } }), null, "a shell signs in to nothing");
});

// app.js's own account painter over one New session dialog. desktop: which layout it is drawn on.
function spawnDialog({ desktop, accounts, tier = "host" }) {
  const app = read("app.js");
  const from = app.indexOf("function spawnAcctPasteClose()");
  const at = app.indexOf("function paintSpawnAcctHint()");
  const block = app.slice(from, app.indexOf("\n}\n", at) + 3);
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const mk = (hidden) => Object.assign(doc.createElement("div"), { hidden });
  const els = {
    "spawn-share-hint": mk(true), "spawn-acct-hint": mk(true), "spawn-acct-paste": mk(true), "spawn-account-row": mk(false),
    tierpick: Object.assign(mk(false), { dataset: { value: tier } }), "runtime-seg": { dataset: { value: tier } }, "spawn-account": { value: "claude-box" },
  };
  const did = [];
  const box = {
    console, document: doc, window: {}, Map, Set, Promise, Array, Object, JSON, Error, AbortController,
    require: (f) => require(path.join(STATIC, f)),
    boxRuntime: "runc", $: (id) => els[id] || null, segValue: (e) => (e && e.dataset && e.dataset.value) || "", currentProfile: () => claude,
    drawerDesktop: () => desktop, getCwd: () => "", accountsCache: accounts, api: async () => ({}), boxLoginMount: () => {},
    closeDialog: (id) => did.push(["close", id]), acctOpenRow: (name) => did.push(["open", name]),
  };
  const ctx = vm.createContext(box);
  vm.runInContext(read("spawnpreview.js") + "\n" + read("tierpick.js"), ctx);
  vm.runInContext(block + "\nthis.paintSpawnAcctHint = paintSpawnAcctHint;", ctx);
  box.paintSpawnAcctHint();
  return { el: els["spawn-acct-hint"], did };
}

test("New session draws the line with Fix, on the desktop and the phone; Fix closes the dialog and opens the claude-box row", () => {
  for (const desktop of [true, false]) {
    const { el, did } = spawnDialog({ desktop, accounts: [DEFAULT, BOX] });
    assert.equal(el.hidden, false, desktop ? "desktop" : "phone");
    assert.ok(el.classList.contains("is-combine"), "what phone.css shows it by");
    assert.deepEqual(el.children.map((c) => c.textContent), [LINE, "Fix"]);
    assert.equal(el.children[1].className, "link");
    el.children[1].onclick();
    assert.deepEqual(did, [["close", "spawn-modal"], ["open", "claude-box"]]);
  }
});

test("on the phone the other account hints stay away, and the line's class goes with the line", () => {
  const noToken = [DEFAULT, { name: "claude-box", provider: "claude", login_state: "token_missing" }];
  assert.equal(spawnDialog({ desktop: false, accounts: noToken, tier: "box" }).el.hidden, true);
  const desk = spawnDialog({ desktop: true, accounts: noToken, tier: "box" }).el;
  assert.equal(desk.hidden, false);
  assert.ok(!desk.classList.contains("is-combine"));
  const locked = [DEFAULT, { ...BOX, login_state: "token_locked" }];
  assert.equal(spawnDialog({ desktop: false, accounts: locked }).el.hidden, true, "the locked line is the desktop's");
});

test("phone.css shows the line, on one row where it fits, with a finger-sized Fix", () => {
  const css = read("phone.css");
  assert.match(css, /#spawn > #spawn-acct-hint\.is-combine:not\(\[hidden\]\) \{ display: flex; flex-wrap: wrap; align-items: center;/);
  assert.match(css, /#spawn-acct-hint\.is-combine \.link \{ min-height: var\(--tap\); min-width: var\(--tap\);/);
});

// --- stored names of a combined account ------------------------------------------------------------------------------------

const LIST = [COMBINED, WORK];

test("acctCanonical: a name in default's aka is default; every other name, and an empty one, stays", () => {
  assert.equal(A.acctCanonical("claude-box", LIST), "default");
  assert.equal(A.acctCanonical("work", LIST), "work");
  assert.equal(A.acctCanonical("default", LIST), "default");
  assert.equal(A.acctCanonical("", LIST), "");
  assert.equal(A.acctCanonical("claude-box", [DEFAULT, BOX]), "claude-box", "not combined");
  assert.equal(A.acctCanonical("claude-box", []), "claude-box", "the list is not read yet");
});

test("the account selects offer no second name, and pick default for the old one", () => {
  assert.deepEqual(A.acctChoices(LIST, "claude-box"), ["default", "work"]);
  assert.deepEqual(A.acctChoices([DEFAULT, BOX], "claude-box"), ["default", "claude-box"]);
});

test("a session row of the old name has no badge and counts on default", async () => {
  const p = page({ server: { accounts: [COMBINED] } });
  await p.box.loadAccounts();
  assert.equal(p.box.acctFor({ account: "claude-box" }), "default");
  assert.equal(p.box.acctBadge({ account: "claude-box" }), null);
  assert.equal(p.box.acctSpawnPick("claude-box", ""), "default", "a Duplicate of it");
  assert.equal(p.box.acctSpawnPick(undefined, "claude-box"), "default", "a project's own");
  assert.equal(p.box.acctPickerValue("claude-box"), "", "the profile selects write default as an empty value");
  assert.equal(p.box.acctPickerValue("default"), "");
  assert.equal(p.box.acctPickerValue("work"), "work");
});

test("End all says nothing about another account for a row of the old name", async () => {
  const p = page({ server: { accounts: LIST } });
  vm.runInContext(read("stoppedbanner.js"), p.box, { filename: "stoppedbanner.js" });
  await p.box.loadAccounts();
  const rows = [{ id: "a", account: "claude-box" }, { id: "b" }, { id: "c", account: "work" }];
  assert.equal(p.box.stoppedOnNamedAccount(rows, ["a", "b"]), false);
  assert.equal(p.box.stoppedOnNamedAccount(rows, ["a", "c"]), true);
});

test("the desktop row is drawn again once the account list says the name is default's", async () => {
  const p = page({ server: { accounts: LIST } });
  vm.runInContext(read("reconcile.js"), p.box, { filename: "reconcile.js" });
  const s = { id: "a", account: "claude-box" };
  const before = p.box.rowSig(s, {});
  await p.box.loadAccounts();
  assert.notEqual(p.box.rowSig(s, {}), before);
});

test("the access view names default for the old name", async () => {
  const p = page({ server: { accounts: LIST }, extra: { require: (f) => require(path.join(STATIC, f)) } });
  for (const f of ["sessionrow.js", "steerrail.js", "accessmodel.js"]) vm.runInContext(read(f), p.box, { filename: f });
  await p.box.loadAccounts();
  const account = (name) => p.box.accessModel({ session: { id: "a", account: name, runtime: "host" }, nowMs: 0 }).containment.account;
  assert.equal(account("claude-box"), "default");
  assert.equal(account("work"), "work");
});

test("remembered choices and the carry-over read the old name as default, and the stored data is not rewritten", () => {
  const stored = { v: 1, profiles: { claude: { t: 1, options: {}, account: "claude-box" } } };
  const copy = JSON.parse(JSON.stringify(stored));
  assert.equal(boxlogin.boxLoginNextAccount({ name: "claude", claude: true }, stored, LIST), "default");
  assert.equal(boxlogin.boxLoginNextAccount({ name: "p", account: "claude-box" }, stored, LIST), "default");
  const plan = spawnform.spawnCarryPlan(stored.profiles.claude, { name: "claude", claude: true, account: "work", options: [] }, LIST);
  assert.equal(plan.account, "default", "the combined account is default");
  const own = spawnform.spawnCarryPlan(stored.profiles.claude, { name: "claude", claude: true, options: [] }, LIST);
  assert.equal(own.account, undefined, "it is the profile's own: nothing to put back");
  assert.deepEqual(own.dropped, []);
  assert.deepEqual(stored, copy);
});

test("the widening rule compares canonical names", () => {
  const touched = spawnform.spawnTouchedPlan({}, "claude-box", { claude: true, options: [] }, LIST);
  assert.equal(touched.account, "default");
  assert.deepEqual(touched.dropped, []);
  const loose = [{ ...COMBINED, inherit_personal: true }, WORK];
  const pinned = spawnform.spawnTouchedPlan({}, "work", { claude: true, account: "claude-box", options: [] }, loose);
  assert.equal(pinned.account, "work");
  const wider = spawnform.spawnTouchedPlan({}, "claude-box", { claude: true, account: "work", options: [] }, loose);
  assert.deepEqual(wider.dropped, [{ label: "Agent account", value: "default" }]);
});

test("the box login rule, the New session hint and the imports row read the old name as default", () => {
  const prof = { account: "claude-box", box_claude_credential: "yes", claude: true };
  assert.equal(boxlogin.boxLoginState(prof, "claude-box", LIST), "token");
  assert.equal(boxlogin.boxLoginState(prof, "default", LIST), "token");
  assert.equal(spawnpreview.spawnAcctHint({ profile: prof, chosen: "claude-box", accounts: LIST, where: { runtime: "box" } }), null);
  assert.equal(importsAccountInherits("claude-box", [{ ...COMBINED, inherit_personal: true }]), true);
  assert.equal(importsAccountInherits("claude-box", LIST), false, "default's tick, not an unlisted account");
});

test("New session's Account row names default for the old name", () => {
  const prof = { name: "p", claude: true, runtime: "box", account: "claude-box", box_claude_credential: "yes" };
  const line = (tier) => spawnpreview.reachModel({ profile: prof, chosen: "claude-box", accounts: LIST, tier }).account;
  assert.equal(line("host"), "default (~/.claude)");
  assert.equal(line("box"), "default · setup-token");
});

test("the project page reads a pin of the old name as default", () => {
  const doc = { name: "p", account: "claude-box" };
  const view = { name: "p", claude: true, bin: "claude", box_claude_credential: "yes" };
  const blocks = profileview.pfvReadView({ view, doc, defs: [], accounts: LIST, boxLogin: { account: "default", state: "token" }, boxRuntime: "runc" }).blocks;
  const login = blocks.find((b) => b.id === "login");
  assert.ok(login.lines[0].startsWith("default · "), login.lines[0]);
  const agent = profileview.pfvDetailView({ view, doc, defs: [], accounts: LIST, boxLogin: { account: "default", state: "token" }, boxRuntime: "runc" }).blocks.find((x) => x.id === "agent");
  assert.ok(agent.lines.length === 2 && !agent.lines.join(" ").includes("claude-box"), agent.lines.join(" "));
});

test("the profile form's account select shows default for the old name", () => {
  const app = read("app.js");
  const at = app.indexOf("function paintPfAccount(");
  const src = app.slice(at, app.indexOf("\n}\n", at) + 3);
  const doc = { readyState: "loading", addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  const sel = new Node("select", doc);
  const box = { console, document: doc, $: () => sel, syncPfAccountWarn: () => {}, syncPfLibHost: () => {}, paintPfImports: () => {} };
  vm.createContext(box);
  vm.runInContext(read("accounts.js") + "\naccountsCache = " + JSON.stringify(LIST) + ";\n" + src + "\nthis.paintPfAccount = paintPfAccount;", box);
  box.paintPfAccount("claude-box");
  assert.deepEqual(sel.children.map((o) => [o.value, o.textContent]), [["", "default (~/.claude)"], ["work", "work"]]);
  assert.equal(sel.value, "");
});

test("the project page's account field shows default for the old name and leaves the stored value", () => {
  const src = read("profilepage.js");
  const fn = (name) => {
    const at = src.indexOf("function " + name + "(");
    return src.slice(at, src.indexOf("\n}\n", at) + 3);
  };
  const doc = { readyState: "loading", addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  const changed = [];
  const box = {
    console, document: doc, pfvUid: 0, pfvState: { edits: {} },
    pfvMk: (tag, cls, text) => Object.assign(new Node(tag, doc), { className: cls || "" }, text == null ? {} : { textContent: text }),
    pfvReg: (rec, key, el) => el,
    pfvDrawLink: () => new Node("button", doc),
    pfvFieldBox: (rec, key, label, control) => control,
    pfvNoLoginHint: () => [],
    pfvChanged: (rec, key) => changed.push(key),
  };
  vm.createContext(box);
  vm.runInContext(read("accounts.js") + "\naccountsCache = " + JSON.stringify(LIST) + ";\n" + fn("pfvSelect") + fn("pfvAccountChoices") + fn("pfvLoginForm"), box);
  const rec = { id: "login", values: { account: "claude-box" }, ui: { fetched: true } };
  const [sel] = box.pfvLoginForm(rec, {});
  assert.deepEqual(sel.children.map((o) => [o.value, o.textContent]), [["", "default (~/.claude)"], ["work", "work"]]);
  assert.equal(sel.value, "");
  assert.equal(rec.values.account, "claude-box", "stored as it was until the person picks");
  assert.deepEqual(changed, []);
  sel.value = "work";
  sel.onchange();
  assert.equal(rec.values.account, "work");
});
