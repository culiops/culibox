"use strict";
// Plan 2 (#172) task 7, the desktop ask strip: F50 (replies off says why there is
// no Yes/No), F51 (the reason Yes/No are disabled is a line on screen, and an
// expanded ask keeps the command on line 1), F65 (a reply shows Sending…, then
// Sent for 2 s under the field instead of a toast) and F63 (the sign-in line a pane
// keeps). app.js and tabs.js are classic scripts that cannot be required, so the
// functions are cut out by name and run in vm against a small fake DOM (the repo
// has no jsdom); the pure decisions are in attention.test.js.
const { test, afterEach } = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { iconStubs } = require("./iconpage.js");
const { ASK_REPLIES_OFF_REASON, ASK_STRIP_REPLIES_OFF_REASON, ASK_STRIP_CUT_REPLIES_OFF_REASON } = require("../static/attention.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function fnSrc(src, name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  const open = src.indexOf("{", src.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < src.length; i++) {
    if (src[i] === "{") depth++;
    else if (src[i] === "}" && --depth === 0) return src.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}
// A top-level `let|const name ... ;` line (one line), for module state the cut functions read.
function declSrc(src, name) {
  const m = new RegExp("^(let|const) " + name + "\\b.*;$", "m").exec(src);
  assert.ok(m, "declaration of " + name + " not found");
  return m[0];
}

// --- a fake DOM: what renderNeedsBody and the composer touch -------------------------
class Node {
  constructor(tag) {
    this.tag = tag; this.children = []; this.parent = null; this.own = "";
    this.attrs = {}; this.dataset = {}; this.title = ""; this.disabled = false; this.isConnected = true; this.value = "";
    this.cls = new Set();
    const self = this;
    this.classList = {
      add: (c) => self.cls.add(c),
      remove: (c) => self.cls.delete(c),
      contains: (c) => self.cls.has(c),
      toggle: (c, on) => { if (on === undefined ? !self.cls.has(c) : on) self.cls.add(c); else self.cls.delete(c); },
    };
  }
  get className() { return [...this.cls].join(" "); }
  set className(v) { this.cls = new Set(String(v).split(/\s+/).filter(Boolean)); }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children.forEach((c) => { c.parent = null; }); this.children = []; this.own = String(v); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  appendChild(c) { if (c.parent) c.remove(); c.parent = this; this.children.push(c); return c; }
  append(...cs) { cs.forEach((c) => (typeof c === "string" ? this.appendChild(Object.assign(new Node("#text"), { own: c })) : this.appendChild(c))); }
  remove() { if (this.parent) { this.parent.children.splice(this.parent.children.indexOf(this), 1); this.parent = null; } }
  after(n) { const p = this.parent; if (n.parent) n.remove(); n.parent = p; p.children.splice(p.children.indexOf(this) + 1, 0, n); }
  get nextElementSibling() { return this.parent ? this.parent.children[this.parent.children.indexOf(this) + 1] || null : null; }
  all(pred, out = []) { for (const c of this.children) { if (pred(c)) out.push(c); c.all(pred, out); } return out; }
  byClass(c) { return this.all((n) => n.cls.has(c)); }
  buttons() { return this.all((n) => n.tag === "button"); }
  focus() {}
}

// A fake clock, so the 300 ms pending delay and the 2 s "Sent" line can be stepped.
function clockFor() {
  const clock = { now: 1000, timers: [], seq: 0 };
  clock.setTimeout = (fn, ms) => { const id = ++clock.seq; clock.timers.push({ id, at: clock.now + (ms || 0), fn }); return id; };
  clock.clearTimeout = (id) => { clock.timers = clock.timers.filter((t) => t.id !== id); };
  clock.tick = (ms) => {
    const end = clock.now + ms;
    for (;;) {
      const due = clock.timers.filter((t) => t.at <= end).sort((a, b) => a.at - b.at || a.id - b.id)[0];
      if (!due) break;
      clock.timers = clock.timers.filter((t) => t !== due);
      clock.now = due.at;
      due.fn();
    }
    clock.now = end;
  };
  return clock;
}

const att = require("../static/attention.js");
const peek = require("../static/peek.js");
const desk = require("../static/deskshell.js");

// page() sets the real global (attention.js and peek.js run in Node, not in the sandbox): put it back
// after every test, so no test depends on the one before it.
const HAD_REPLIES = Object.prototype.hasOwnProperty.call(globalThis, "repliesEnabled");
const REPLIES_WAS = globalThis.repliesEnabled;
afterEach(() => { if (HAD_REPLIES) globalThis.repliesEnabled = REPLIES_WAS; else delete globalThis.repliesEnabled; });

// One page: the functions under test plus the page state and stand-ins they read.
function page(over) {
  const clock = clockFor();
  const toasts = [];
  const appSrc = read("app.js");
  const posts = [];
  const box = {
    document: { createElement: (t) => new Node(t), createTextNode: (t) => Object.assign(new Node("#text"), { own: t }) },
    window: { innerWidth: 1440 }, console, Promise, JSON, Date: { now: () => clock.now }, Set, Map, String, Array, Number, Object,
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout,
    showToast: (m, o) => toasts.push({ m, o }),
    cardContent: att.cardContent, answerState: att.answerState, askStripReason: att.askStripReason, maskHint: att.maskHint, bashCommand: desk.bashCommand,
    sendState: peek.sendState, replyTextError: peek.replyTextError,
    lastSessions: [], pendingAnswers: new Set(), cardPeekCache: new Map(), cardAskSeen: new Map(), cardExpanded: new Set(),
    refreshSessions: () => Promise.resolve(),
    toggleCardPeek: () => {}, sendAnswer: () => {}, closeDrawerFor: () => {}, openTerminal: () => {}, openReplySheet: () => {},
    mobileActive: () => false, sessionRowFor: () => null, buildEnableRepliesButton: () => new Node("button"),
    postReplyable: async () => true, renderSSOBody: () => new Node("div"), renderStoreBody: () => new Node("div"),
    repliesEnabled: true,
    fetch: (url, init) => { posts.push({ url, init }); return box.fetchImpl(url, init); },
    fetchImpl: async () => ({ status: 204 }),
  };
  const ctx = vm.createContext(box);
  const run = (src) => new vm.Script(src).runInContext(ctx);
  run(read("pending.js").replace(/if \(typeof module[\s\S]*$/, ""));
  run([
    declSrc(appSrc, "replyFocused"), declSrc(appSrc, "pendingSends"), declSrc(appSrc, "replyDraft"),
    declSrc(appSrc, "REPLY_SENT_MS"), declSrc(appSrc, "REPLY_ERROR_MS"), declSrc(appSrc, "replyFlash"),
    fnSrc(appSrc, "syncMaskHint"), fnSrc(appSrc, "sendReplyFor"), fnSrc(appSrc, "buildReplyComposer"), fnSrc(appSrc, "buildCardComposer"),
    fnSrc(appSrc, "stripOpenButton"), fnSrc(appSrc, "renderNeedsBody"), fnSrc(appSrc, "pruneReplyFlash"),
    "globalThis.buildCardComposer = buildCardComposer; globalThis.renderNeedsBody = renderNeedsBody; globalThis.sendReplyFor = sendReplyFor;",
    "globalThis.pendingSends = pendingSends; globalThis.replyFlash = replyFlash; globalThis.pruneReplyFlash = pruneReplyFlash;",
  ].join("\n"));
  if (over) Object.assign(box, over);
  // attention.js and peek.js run here in Node, not in the sandbox: they read the real global.
  globalThis.repliesEnabled = box.repliesEnabled;
  return { box, clock, toasts, posts };
}

const ASK = { id: "s1", name: "s1", activity: "waiting", need: "ask", ask: "Bash(git push origin main)", ask_full: "Bash(git push origin main --force)", claude: true, replyable: true };

// --- F50 / F51: the lines of the ask strip's body ------------------------------------
function body(p, s, expanded, opts) {
  p.box.lastSessions = [s];
  if (expanded) { p.box.cardExpanded.add(s.id); p.box.cardAskSeen.set(s.id, s.ask_full); }
  return p.box.renderNeedsBody(s, { strip: true, ...opts });
}
const lines = (b) => b.children.map((c) => (c.cls.has("nacts") ? "[acts]" : c.cls.has("rep") ? "[reply]" : c.cls.has("askfull") ? "pre:" + c.textContent : c.textContent));
const yesNo = (b) => b.byClass("nacts")[0].buttons().filter((x) => x.dataset.choice);

test("F50: replies off, an ask strip has no Yes/No and says where to answer", () => {
  const p = page({ repliesEnabled: false });
  const b = body(p, ASK, false);
  assert.strictEqual(yesNo(b).length, 0, "no Yes/No");
  assert.deepStrictEqual(lines(b), ["git push origin main", "[acts]", ASK_STRIP_REPLIES_OFF_REASON]);
  assert.ok(b.byClass("peek-why").length === 1, "the line is the strip's .peek-why");
  // Open terminal is still the way to answer.
  assert.deepStrictEqual(b.byClass("nacts")[0].buttons().map((x) => x.textContent), ["Open terminal"]);
  // A turn has no Yes/No to explain: nothing is said.
  const turn = { id: "t", activity: "waiting", need: "turn", claude: true, replyable: true, summary: "done" };
  assert.strictEqual(body(page({ repliesEnabled: false }), turn, false).byClass("peek-why").length, 0);
  // Not yet heard from /api/meta: no claim.
  const q = page({ repliesEnabled: undefined });
  assert.strictEqual(body(q, ASK, false).byClass("peek-why").length, 0);
});

test("#145: replies off, a cut command in the strip says it is cut and where replies are turned on", () => {
  const cutAsk = "Bash(" + "x".repeat(74) + "…";
  assert.strictEqual(Array.from(cutAsk).length, 80);
  const s = { ...ASK, ask: cutAsk, ask_full: undefined };
  const b = body(page({ repliesEnabled: false }), s, false);
  assert.deepStrictEqual(lines(b), ["x".repeat(74) + "…", "[acts]", ASK_STRIP_CUT_REPLIES_OFF_REASON]);
  // 79 runes with the ellipsis, and 80 or 79 runes without it, are not cuts.
  for (const ask of ["Bash(" + "x".repeat(73) + "…", "Bash(" + "x".repeat(75), "Bash(" + "x".repeat(74)]) {
    const t = body(page({ repliesEnabled: false }), { ...ASK, ask, ask_full: undefined }, false);
    assert.strictEqual(t.byClass("peek-why")[0].textContent, ASK_STRIP_REPLIES_OFF_REASON, ask.length + " chars");
  }
});

test("#145: the phone card (strip: false) keeps today's replies-off line, even for a cut ask", () => {
  const cutAsk = "Bash(" + "x".repeat(74) + "…";
  const p = page({ repliesEnabled: false });
  const s = { ...ASK, ask: cutAsk, ask_full: undefined };
  p.box.lastSessions = [s];
  const b = p.box.renderNeedsBody(s, { strip: false });
  assert.strictEqual(b.byClass("peek-why")[0].textContent, ASK_REPLIES_OFF_REASON);
  assert.strictEqual(ASK_REPLIES_OFF_REASON, "Answer in the terminal · remote replies are off");
});

test("F51: replies on and collapsed, the reason Yes/No are disabled is a line, not only a tooltip", () => {
  const p = page();
  const b = body(p, ASK, false);
  const [yes, no] = yesNo(b);
  assert.deepStrictEqual([yes.textContent, no.textContent], ["Yes", "No"]);
  assert.ok(yes.disabled && no.disabled, "disabled until expanded");
  assert.ok(yes.cls.has("off") && no.cls.has("off"));
  assert.strictEqual(yes.title, "Expand to see the full command first", "the tooltip stays");
  assert.deepStrictEqual(lines(b), ["git push origin main", "[acts]", "Expand to see the full command first"]);
  assert.strictEqual(b.byClass("peek-why")[0].textContent, "Expand to see the full command first");
});

test("F51: expanded, line 1 is still the command and the peek message is on its own line below it", () => {
  const p = page();
  p.box.cardPeekCache.set("s1", { text: "I will push the branch so CI can run.", muted: false });
  const b = body(p, ASK, true);
  assert.deepStrictEqual(lines(b), [
    "git push origin main",
    "I will push the branch so CI can run.",
    "pre:Bash(git push origin main --force)",
    "[acts]",
  ]);
  assert.ok(b.children[0].cls.has("peektxt") && b.children[0].cls.has("ask"), "line 1 is the toggle");
  assert.strictEqual(b.children[0].getAttribute("aria-expanded"), "true");
  assert.ok(b.children[1].cls.has("askmsg"), "the message has its own line");
  const [yes, no] = yesNo(b);
  assert.ok(!yes.disabled && !no.disabled, "Yes/No unlock once the command was read");
  assert.strictEqual(b.byClass("peek-why").length, 0, "nothing left to explain");
});

test("task 9b: the strip's command is what the frame draws, the command alone after the label 'Asks to run'", () => {
  const p = page();
  const first = (s, expanded) => body(p, s, expanded).children[0];
  // Bash(<cmd>): the command, in the mono toggle line; nested parentheses stay.
  assert.strictEqual(first({ ...ASK, ask: "Bash(echo $(date))" }, false).textContent, "echo $(date)");
  assert.ok(first(ASK, false).cls.has("ask"), "still the mono .peektxt.ask");
  // Any other tool keeps Tool(args) as the server wrote it.
  assert.strictEqual(first({ ...ASK, ask: "Read(/etc/hosts)" }, false).textContent, "Read(/etc/hosts)");
  assert.strictEqual(first({ ...ASK, ask: "WebFetch" }, false).textContent, "WebFetch");
  assert.strictEqual(first({ ...ASK, ask: "Bash()" }, false).textContent, "Bash()");
  // A call cut at the server's limit keeps its ellipsis and loses nothing else.
  assert.strictEqual(first({ ...ASK, ask: "Bash(find / -name x…" }, false).textContent, "find / -name x…");
  // No tool call text: the summary / waiting line, untouched.
  assert.strictEqual(first({ ...ASK, ask: "", summary: "**ok**" }, false).textContent, "ok");
  // Expanded: line 1 is still the command (F51), the toggle's title and role are unchanged.
  const e = first(ASK, true);
  assert.strictEqual(e.textContent, "git push origin main");
  assert.strictEqual(e.getAttribute("aria-expanded"), "true");
});

test("task 9b: every button of the strip is the kit's 24px .btn-sm, Yes also the amber .btn-yes", () => {
  const p = page();
  const b = body(p, ASK, true);
  const [yes, no] = yesNo(b);
  assert.strictEqual(yes.className, "btn btn-sm btn-yes");
  assert.strictEqual(no.className, "btn btn-sm", "No is the secondary .btn-sm");
  assert.ok(!yes.cls.has("off") && !no.cls.has("off"));
  const open = b.byClass("nacts")[0].buttons().find((x) => x.textContent === "Open terminal");
  assert.ok(open.cls.has("btn-sm"));
  // Disabled keeps the classes (the look is CSS): the collapsed ask.
  const c = yesNo(body(page(), ASK, false));
  assert.deepStrictEqual(c.map((x) => x.className), ["btn btn-sm btn-yes off", "btn btn-sm off"]);
  // Reply controls in the strip are small too: Disallow replies (replies on, a replyable turn), Enable replies.
  const turn = { id: "t", name: "t", activity: "waiting", need: "turn", claude: true, replyable: true, summary: "done" };
  const dis = body(page(), turn, false).byClass("nacts")[0].buttons().find((x) => x.textContent === "Disallow replies");
  assert.strictEqual(dis.className, "btn btn-sm");
  const en = body(page(), { ...turn, replyable: false }, false).byClass("nacts")[0].buttons()[0];
  assert.ok(en.cls.has("btn-sm"), "Enable replies");
});

test("task 9b: the sign-in strip's buttons are .btn-sm too, Sign in still the primary", () => {
  const app = read("app.js");
  const sso = (opts) => {
    const box = {
      document: { createElement: (t) => new Node(t), createTextNode: (t) => Object.assign(new Node("#text"), { own: t }) },
      ensureSSOStatus: () => {}, ssoModel: () => ({ text: "AWS sign-in expired", login: null, command: "aws sso login --profile x" }),
      ssoNote: (t) => Object.assign(new Node("p"), { own: t }), ssoStarting: new Set(), ssoSignIn: () => {}, copyText: () => {}, showToast: () => {},
      stripOpenButton: (s) => { const b = new Node("button"); b.className = "btn btn-sm"; b.textContent = "Open terminal"; return b; },
      openTerminal: () => {}, buildCardComposer: () => ({ form: new Node("form"), why: new Node("span"), refresh() {} }),
      mobileActive: () => false, window: { innerWidth: 1440 }, ssoExpiryText: () => "", ssoTimeLeft: () => "", ssoCodeEl: () => new Node("div"),
    };
    const ctx = vm.createContext(box);
    new vm.Script(fnSrc(app, "renderSSOBody") + "\nglobalThis.renderSSOBody = renderSSOBody;").runInContext(ctx);
    return box.renderSSOBody({ id: "s1", name: "s1" }, opts).byClass("nacts")[0].buttons();
  };
  const strip = sso({ strip: true });
  assert.deepStrictEqual(strip.map((b) => b.textContent), ["Sign in", "Copy host command", "Open terminal"]);
  assert.deepStrictEqual(strip.map((b) => b.className), ["btn pri btn-sm", "btn btn-sm", "btn btn-sm"]);
  // The card outside the strip (the Access view's card, the phone's) keeps the plain buttons.
  assert.deepStrictEqual(sso({ bare: true }).map((b) => b.className), ["btn pri", "btn"]);
  assert.deepStrictEqual(sso({ mobile: true }).map((b) => b.className), ["btn pri", "btn"]);
});

test("task 9b: outside the strip (the needs-you card) Yes/No keep the plain .btn", () => {
  const p = page();
  p.box.lastSessions = [ASK];
  p.box.cardExpanded.add(ASK.id); p.box.cardAskSeen.set(ASK.id, ASK.ask_full);
  const b = p.box.renderNeedsBody(ASK, {});
  const [yes, no] = yesNo(b);
  assert.deepStrictEqual([yes.textContent, yes.className, no.className], ["1 Yes", "btn", "btn"]);
});

test("task 9b: the strip's mask note follows the command it shows", () => {
  const p = page();
  const b = body(p, { ...ASK, ask: "Bash(echo [masked:aws-key-id])" }, false);
  assert.strictEqual(b.children[0].textContent, "echo [masked:aws-key-id]");
  assert.strictEqual(b.byClass("maskhint").length, 1);
});

test("F51: expanded with no message yet (a tool call has none) shows no message line; loading shows none either", () => {
  const p = page();
  p.box.cardPeekCache.set("s1", { text: "No message yet.", muted: true });
  assert.deepStrictEqual(lines(body(p, ASK, true)), ["git push origin main", "pre:Bash(git push origin main --force)", "[acts]"]);
  const q = page(); // nothing fetched yet
  assert.deepStrictEqual(lines(body(q, ASK, true)), ["git push origin main", "pre:Bash(git push origin main --force)", "[acts]"]);
});

test("F51: a message that carries a mask token gets the display-mask note under its own line", () => {
  const p = page();
  p.box.cardPeekCache.set("s1", { text: "token is [masked:aws-key] ok", muted: false });
  const b = body(p, ASK, true);
  assert.strictEqual(b.children[1].textContent, "token is [masked:aws-key] ok");
  assert.match(b.children[2].textContent, /Display mask/);
});

test("a turn strip still swaps its one line for the full message when expanded (unchanged)", () => {
  const turn = { id: "t", name: "t", activity: "waiting", need: "turn", claude: true, replyable: true, reply_ready: true, summary: "short **summary**" };
  const p = page();
  assert.strictEqual(body(p, turn, false).children[0].textContent, "short **summary**".replace(/\*\*/g, ""));
  const q = page();
  q.box.cardPeekCache.set("t", { text: "The whole message, long.", muted: false });
  assert.strictEqual(body(q, turn, true).children[0].textContent, "The whole message, long.");
});

// --- F65: Sending…, then Sent ----------------------------------------------------------
const TURN = { id: "s1", name: "s1", activity: "waiting", need: "turn", claude: true, replyable: true, reply_ready: true, summary: "done" };
function composer(p, s) {
  p.box.lastSessions = [s || TURN];
  const c = p.box.buildCardComposer(s || TURN);
  c.refresh();
  const [input, send] = c.form.children;
  return { c, input, send, why: c.why };
}
function held(p) { // a message POST the test settles by hand
  let settle;
  p.box.fetchImpl = () => new Promise((res) => { settle = res; });
  return (status) => settle({ status });
}
const flush = () => new Promise((r) => setImmediate(r));

test("F65: a reply shows Sending… on the button while it runs, then Sent for 2 s under the field, and no toast", async () => {
  const p = page();
  const { c, input, send, why } = composer(p);
  const settle = held(p);
  input.value = "go ahead";
  const done = c.send("go ahead");
  assert.strictEqual(send.disabled, true, "closed at once");
  assert.strictEqual(send.textContent, "send", "a quick send never flickers a label");
  p.clock.tick(299);
  assert.strictEqual(send.textContent, "send");
  p.clock.tick(1);
  assert.strictEqual(send.textContent, "Sending…");
  assert.ok(send.cls.has("busy"));
  assert.strictEqual(send.getAttribute("aria-busy"), "true");
  settle(204);
  await done;
  assert.strictEqual(send.textContent, "send", "the label is restored");
  assert.ok(!send.cls.has("busy"));
  assert.strictEqual(send.getAttribute("aria-busy"), null);
  assert.strictEqual(send.disabled, false, "the gate is open again");
  assert.strictEqual(input.value, "", "the field is cleared");
  assert.strictEqual(why.textContent, "Sent");
  assert.deepStrictEqual(p.toasts, [], "no Sent toast on desktop");
  assert.match(p.posts[0].url, /\/api\/sessions\/s1\/message$/);
  p.clock.tick(1999);
  assert.strictEqual(why.textContent, "Sent");
  p.clock.tick(1);
  assert.strictEqual(why.textContent, "", "gone after 2000 ms");
});

test("F65: Sent survives the strip being rebuilt inside its 2 s", async () => {
  const p = page();
  const first = composer(p);
  const settle = held(p);
  const done = first.c.send("go");
  settle(204);
  await done;
  p.clock.tick(500);
  // The poll replaced the strip: a fresh composer for the same session.
  const second = composer(p);
  assert.strictEqual(second.why.textContent, "Sent");
  p.clock.tick(1500);
  assert.strictEqual(second.why.textContent, "", "the new line clears on the same deadline");
});

test("F65: a refused send shows its reason on the line and puts the button back", async () => {
  const p = page();
  const { c, input, send, why } = composer(p);
  const settle = held(p);
  input.value = "go";
  const done = c.send("go");
  p.clock.tick(400);
  assert.strictEqual(send.textContent, "Sending…");
  settle(409);
  await done;
  assert.strictEqual(why.textContent, "Session is not ready for a message right now.");
  assert.strictEqual(send.textContent, "send");
  assert.strictEqual(send.disabled, false);
  assert.strictEqual(input.value, "go", "what was typed is kept");
  assert.deepStrictEqual(p.toasts.map((t) => t.m), ["Session is not ready for a message right now."], "the error toast is unchanged");
  p.clock.tick(29000);
  assert.strictEqual(why.textContent, "Session is not ready for a message right now.", "an error stays long enough to read after looking away");
  p.clock.tick(1000);
  assert.strictEqual(why.textContent, "", "but not for ever: it described a moment");
  // The next attempt starts clean.
  p.box.fetchImpl = async () => ({ status: 204 });
  await c.send("go");
  assert.strictEqual(why.textContent, "Sent");
});

test("F65: a network failure says so on the line too", async () => {
  const p = page();
  const { c, why, send } = composer(p);
  p.box.fetchImpl = () => Promise.reject(new Error("offline"));
  await c.send("go");
  assert.strictEqual(why.textContent, "Send failed: no connection.");
  assert.strictEqual(send.disabled, false);
});

test("F65: a session that left the list takes its leftover line with it", () => {
  const p = page();
  p.box.replyFlash.set("gone", { text: "Send failed: no connection.", until: Date.now() + 30000 });
  p.box.replyFlash.set("s1", { text: "Sent", until: Date.now() + 2000 });
  p.box.lastSessions = [TURN];
  p.box.pruneReplyFlash();
  assert.deepStrictEqual([...p.box.replyFlash.keys()], ["s1"]);
  assert.match(fnSrc(read("app.js"), "refreshSessionsRun"), /pruneReplyFlash\(\);/);
});

test("F65: a second tap while one is in flight sends nothing more", async () => {
  const p = page();
  const { c } = composer(p);
  const settle = held(p);
  const a = c.send("one");
  await c.send("two");
  assert.strictEqual(p.posts.length, 1);
  settle(204);
  await a;
});

test("F65: the phone keeps its Sent toast (sendReplyFor with no options, buildReplyStrip's own toast)", async () => {
  const p = page();
  assert.strictEqual(await p.box.sendReplyFor(TURN, "1"), true);
  assert.deepStrictEqual(p.toasts.map((t) => t.m), ["Sent"]);
  const tabs = read("tabs.js");
  const strip = fnSrc(tabs, "buildReplyStrip");
  assert.match(strip, /fld\.value = "";\n\s+showToast\("Sent"\);/);
});

// --- F63: the sign-in line ---------------------------------------------------------------
function ssoPage(sessions) {
  const clock = clockFor();
  const toasts = [];
  const toastOpts = [];
  const sent = [];
  const synced = [];
  const appSrc = read("app.js");
  const box = {
    console, Promise, JSON, Set, Map, String, Array,
    window: { innerWidth: 1440 }, mobileActive: () => false,
    lastSessions: sessions, showToast: (m, o) => { toasts.push(m); toastOpts.push(o); }, ssoDoneKeep: att.ssoDoneKeep, connSSOSources: att.connSSOSources,
    cells: [{ repaintReply: () => synced.push("repaint") }],
    sendReplyFor: async (s, text) => { sent.push([s.id, text]); return true; },
  };
  const ctx = vm.createContext(box);
  new vm.Script([
    read("elevation.js"), // the page's own ssoRetryOffer and SSO_RETRY_TEXT, reading this context's repliesEnabled
    declSrc(appSrc, "SSO_DONE_TOAST"), declSrc(appSrc, "ssoDone"), declSrc(appSrc, "ssoDoneHeard"),
    fnSrc(appSrc, "markSSODone"), fnSrc(appSrc, "pruneSSODone"), fnSrc(appSrc, "dismissSSODone"), fnSrc(appSrc, "ssoDoneShown"),
    fnSrc(appSrc, "ssoDoneFirstShow"), fnSrc(appSrc, "ssoDoneToast"), declSrc(appSrc, "ssoRetriesSending"), fnSrc(appSrc, "ssoRetry"),
    "globalThis.api = { markSSODone, pruneSSODone, dismissSSODone, ssoDoneShown, ssoDoneFirstShow, ssoDone, ssoDoneHeard, SSO_DONE_TOAST, ssoDoneToast, ssoRetry };",
  ].join("\n")).runInContext(ctx);
  return { box, api: box.api, synced, toasts, toastOpts, sent, clock };
}

test("F63: a finished sign-in is kept per session, with the activity it saw, and repainted", () => {
  const p = ssoPage([{ id: "a", activity: "waiting", need: "turn" }, { id: "b", activity: "working" }]);
  p.api.markSSODone("a");
  assert.strictEqual(p.api.ssoDone.get("a"), "waiting");
  assert.deepStrictEqual(p.synced, ["repaint"]);
  assert.strictEqual(p.api.ssoDoneShown({ id: "a", need: "turn" }), true);
  assert.strictEqual(p.api.ssoDoneShown({ id: "b" }), false);
  // While the sign-in need is still on the record (the poll has not seen it cleared) the strip is the SSO form.
  assert.strictEqual(p.api.ssoDoneShown({ id: "a", need: "sso" }), false);
  assert.strictEqual(p.api.ssoDoneShown({ id: "a", aws_connections: [{ name: "x", sso_expired: "corp" }] }), false);
});

test("F63: each poll keeps the line until not-working becomes working, or the session ends or leaves", () => {
  const p = ssoPage([{ id: "a", activity: "waiting" }, { id: "w", activity: "working" }, { id: "x", activity: "waiting" }, { id: "g", activity: "waiting" }]);
  for (const id of ["a", "w", "x", "g"]) p.api.markSSODone(id);
  // poll: a still waiting, w still working, x exited, g left the list
  p.box.lastSessions = [{ id: "a", activity: "waiting" }, { id: "w", activity: "working" }, { id: "x", activity: "done", exited: true }];
  p.api.pruneSSODone();
  assert.deepStrictEqual([...p.api.ssoDone.keys()].sort(), ["a", "w"]);
  // poll: a starts working (drops); w stops (stays, remembers it stopped)
  p.box.lastSessions = [{ id: "a", activity: "working" }, { id: "w", activity: "waiting" }];
  p.api.pruneSSODone();
  assert.deepStrictEqual([...p.api.ssoDone.keys()], ["w"]);
  // poll: w starts working again: it took the retry up
  p.box.lastSessions = [{ id: "w", activity: "working" }];
  p.api.pruneSSODone();
  assert.strictEqual(p.api.ssoDone.size, 0);
});

test("F63: the ✕ drops the line and repaints", () => {
  const p = ssoPage([{ id: "a", activity: "waiting" }]);
  p.api.markSSODone("a");
  p.synced.length = 0;
  p.api.dismissSSODone("a");
  assert.strictEqual(p.api.ssoDone.has("a"), false);
  assert.deepStrictEqual(p.synced, ["repaint"]);
});

test("F63: the toast sites keep their exact call, each followed by the mark; the line's text is the toast's", () => {
  const app = read("app.js");
  const tick = fnSrc(app, "ssoPollTick");
  const signIn = fnSrc(app, "ssoSignIn");
  // Each site calls ssoDoneToast(id), which is the one place that toasts and marks (U3: it adds the retry offer).
  assert.strictEqual((tick.match(/ssoDoneToast\(id\);/g) || []).length, 2);
  assert.strictEqual((signIn.match(/ssoDoneToast\(id\);/g) || []).length, 1);
  assert.strictEqual((tick + signIn).includes("showToast(SSO_DONE_TOAST"), false);
  assert.strictEqual((tick + signIn).includes("markSSODone("), false);
  const done = fnSrc(app, "ssoDoneToast");
  assert.strictEqual((done.match(/showToast\(SSO_DONE_TOAST, /g) || []).length, 1);
  assert.strictEqual((done.match(/markSSODone\(id\);/g) || []).length, 1);
  assert.match(app, /const SSO_DONE_TOAST = "Signed in\. The agent's next AWS call works\. Tell it to retry if it stopped\.";/);
  // refreshSessions sweeps the kept lines right after pruneSSO, before the panes repaint.
  const poll = fnSrc(app, "refreshSessionsRun");
  assert.ok(poll.indexOf("pruneSSO();") >= 0 && poll.indexOf("pruneSSODone();") > poll.indexOf("pruneSSO();"));
  assert.ok(poll.indexOf("pruneSSODone();") < poll.indexOf("c.repaintReply()"));
});

test("F63: buildNeedStrip draws the line with a ✕, alone as a neutral strip or as the last row of a need strip", () => {
  const tabs = read("tabs.js");
  const mk = (done) => {
    const dismissed = [];
    const heard = new Set();
    const box = {
      document: { createElement: (t) => new Node(t) }, cardContent: () => ({}), cardExpanded: new Set(), stripLabel: (l) => l,
      renderNeedsBody: () => new Node("div"), ResizeObserver: undefined, SSO_DONE_TOAST: "Signed in. The agent's next AWS call works. Tell it to retry if it stopped.",
      ssoDoneShown: () => done, dismissSSODone: (id) => dismissed.push(id), ssoRetry() {},
      ssoDoneFirstShow: (id) => { if (heard.has(id)) return false; heard.add(id); return true; },
      ...iconStubs(() => new Node("svg")),
    };
      const ctx = vm.createContext(box);
    new vm.Script(read("elevation.js") + "\n" + fnSrc(tabs, "buildSSODoneLine") + "\n" + fnSrc(tabs, "buildNeedStrip") + "\nglobalThis.buildNeedStrip = buildNeedStrip;").runInContext(ctx);
    return { build: box.buildNeedStrip, dismissed };
  };
  const m = mk(true);
  // Alone: no need, the neutral .is-done strip.
  const alone = m.build({ id: "a" }, null, null);
  assert.strictEqual(alone.className, "needstrip is-done");
  const line = alone.byClass("ssodone")[0];
  assert.strictEqual(line.byClass("ssodone-txt")[0].textContent, "Signed in. The agent's next AWS call works. Tell it to retry if it stopped.");
  const x = line.buttons()[0];
  assert.strictEqual(x.className, "btn btn-ghost btn-icon btn-sm");
  assert.strictEqual(x.getAttribute("aria-label"), "Dismiss");
  assert.strictEqual(x.title, "Dismiss");
  // every icon-only control has an aria-label: the dismiss is the x glyph (14), not the text ✕.
  assert.strictEqual(x.textContent, "");
  assert.deepStrictEqual(x.children.map((n) => [n.getAttribute("data-icon"), n.getAttribute("width")]), [["x", "14"]]);
  assert.ok(x.getAttribute("aria-label").trim());
  x.onclick({ stopPropagation() {} });
  assert.deepStrictEqual(m.dismissed, ["a"]);
  // Under a need: the same line is the strip's last row, the strip keeps its own tone.
  const under = m.build({ id: "a" }, { label: "your turn", text: "t", tone: "done" }, null);
  assert.strictEqual(under.className, "needstrip is-done");
  assert.strictEqual(under.children[under.children.length - 1].className, "ssodone");
  const amber = m.build({ id: "a" }, { label: "asks", text: "t", tone: "block" }, null);
  assert.strictEqual(amber.className, "needstrip");
  assert.strictEqual(amber.children[amber.children.length - 1].className, "ssodone");
  // Not kept: nothing added.
  const none = mk(false).build({ id: "a" }, { label: "asks", text: "t", tone: "block" }, null);
  assert.strictEqual(none.byClass("ssodone").length, 0);
});

test("F63 (U3): the done toast offers Tell it to retry only for a replyable session; the press sends the fixed text through the reply path", async () => {
  const p = ssoPage([{ id: "a", activity: "waiting", replyable: true }, { id: "b", activity: "waiting", replyable: false }]);
  p.box.repliesEnabled = true;
  p.api.ssoDoneToast("a");
  assert.strictEqual(p.toasts[0], p.api.SSO_DONE_TOAST);
  assert.strictEqual(p.toastOpts[0].link.label, "Tell it to retry");
  assert.strictEqual(p.api.ssoDone.has("a"), true, "the kept line is marked next to the toast");
  p.api.ssoDoneToast("b");
  assert.strictEqual(p.toasts[1], p.api.SSO_DONE_TOAST);
  assert.strictEqual(p.toastOpts[1].link, undefined, "a session that does not take replies gets no offer");
  assert.strictEqual(p.api.ssoDone.has("b"), true);
  // Replies switched off server-side: no offer for anyone.
  p.box.repliesEnabled = false;
  p.api.ssoDoneToast("a");
  assert.strictEqual(p.toastOpts[2].link, undefined);
  p.box.repliesEnabled = true;
  p.api.ssoDoneToast("a");
  await p.toastOpts[3].link.run();
  assert.deepStrictEqual(p.sent, [["a", "The AWS sign-in is renewed. Retry the step that failed."]]);
  assert.strictEqual(p.api.ssoDoneShown({ id: "a", need: "turn" }), false, "a sent retry takes the kept line away");
  assert.strictEqual(p.toasts.length, 4, "no error toast on the happy path");
});

test("F63 (U3): a failed send keeps the line; a second press while one is in flight sends nothing", async () => {
  const p = ssoPage([{ id: "a", activity: "waiting", replyable: true }]);
  p.box.repliesEnabled = true;
  let release;
  p.box.sendReplyFor = (s, text) => { p.sent.push([s.id, text]); return new Promise((r) => { release = r; }); };
  p.api.markSSODone("a");
  const first = p.api.ssoRetry("a");
  await p.api.ssoRetry("a");
  assert.strictEqual(p.sent.length, 1, "the second press is ignored while the first is out");
  release(false);
  await first;
  assert.strictEqual(p.api.ssoDone.has("a"), true, "a refused send leaves the line for another try");
  p.box.sendReplyFor = async (s, text) => { p.sent.push([s.id, text]); return true; };
  await p.api.ssoRetry("a");
  assert.strictEqual(p.sent.length, 2);
  assert.strictEqual(p.api.ssoDone.has("a"), false);
});

test("F63 (U3): a session that stopped taking replies is not typed into", async () => {
  const sessions = [{ id: "a", activity: "waiting", replyable: true }, { id: "g", activity: "waiting", replyable: true }];
  const p = ssoPage(sessions);
  p.box.repliesEnabled = true;
  p.api.ssoDoneToast("a");
  const run = p.toastOpts[0].link.run;
  p.toasts.length = 0;
  sessions[0].replyable = false; // revoked between the sign-in and the press
  await run();
  assert.deepStrictEqual(p.sent, []);
  assert.deepStrictEqual(p.toasts, ["This session does not take replies."], "not replyable");
  assert.strictEqual(p.toastOpts[p.toastOpts.length - 1].error, true);
  // an ended session, a session that left the list, and replies off server-side each say their own cause
  p.toasts.length = 0;
  sessions[1].exited = true;
  await p.api.ssoRetry("g");
  await p.api.ssoRetry("gone");
  p.box.repliesEnabled = false;
  sessions[0].replyable = true;
  await p.api.ssoRetry("a");
  assert.deepStrictEqual(p.sent, []);
  assert.deepStrictEqual(p.toasts, ["That session has stopped.", "That session is gone.", "Replies are not enabled for this session."]);
  // replies off wins over a gone or stopped session: it is the one thing the user can change
  p.toasts.length = 0;
  await p.api.ssoRetry("g");
  await p.api.ssoRetry("gone");
  assert.deepStrictEqual(p.toasts, ["Replies are not enabled for this session.", "Replies are not enabled for this session."]);
});

test("buildSSODoneLine (U3): the kept line carries Tell it to retry only where replies are taken", () => {
  const tabs = read("tabs.js");
  const retried = [];
  const box = { document: { createElement: (t) => new Node(t) }, SSO_DONE_TOAST: "Signed in.", dismissSSODone() {}, ssoDoneFirstShow: () => false,
    ssoRetry: (id) => retried.push(id), ...iconStubs(() => new Node("svg")) };
  const ctx = vm.createContext(box);
  new vm.Script(read("elevation.js") + "\n" + fnSrc(tabs, "buildSSODoneLine") + "\nglobalThis.build = buildSSODoneLine;").runInContext(ctx);
  box.repliesEnabled = true;
  const withOffer = box.build({ id: "a", replyable: true });
  const btns = withOffer.buttons();
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Tell it to retry", ""], "the retry sits before the dismiss x");
  assert.strictEqual(btns[1].getAttribute("aria-label"), "Dismiss");
  btns[0].onclick({ stopPropagation() {} });
  assert.deepStrictEqual(retried, ["a"]);
  for (const s of [{ id: "b", replyable: false }, { id: "c", replyable: true, exited: true }, { id: "d" }]) {
    assert.deepStrictEqual(box.build(s).buttons().map((b) => b.getAttribute("aria-label")), ["Dismiss"], JSON.stringify(s));
  }
  box.repliesEnabled = false;
  assert.deepStrictEqual(box.build({ id: "a", replyable: true }).buttons().map((b) => b.getAttribute("aria-label")), ["Dismiss"]);
});

// The line is a live region the first time it appears for a sign-in, so a screen reader reads it once;
// a strip rebuild (a poll that moved something else) draws it again without the role and stays quiet.
test("F63: the kept line is role=status only the first time it appears; a rebuild is silent", () => {
  const tabs = read("tabs.js");
  const heard = new Set();
  const box = { document: { createElement: (t) => new Node(t) }, SSO_DONE_TOAST: "Signed in.", dismissSSODone() {}, ssoRetry() {}, ...iconStubs(() => new Node("svg")),
    ssoDoneFirstShow: (id) => { if (heard.has(id)) return false; heard.add(id); return true; } };
  const ctx = vm.createContext(box);
  new vm.Script(read("elevation.js") + "\n" + fnSrc(tabs, "buildSSODoneLine") + "\nglobalThis.build = buildSSODoneLine;").runInContext(ctx);
  const first = box.build({ id: "a" });
  assert.strictEqual(first.getAttribute("role"), "status", "first appearance: announced");
  const again = box.build({ id: "a" });
  assert.strictEqual(again.getAttribute("role"), null, "a rebuild of the same line: not announced again");
  assert.strictEqual(again.byClass("ssodone-txt")[0].textContent, "Signed in.", "it still draws the same line");
  assert.strictEqual(box.build({ id: "b" }).getAttribute("role"), "status", "another session's line is its own first");
});

test("F63: a line that goes away (✕, prune, a new sign-in) is announced again the next time it appears", () => {
  const p = ssoPage([{ id: "a", activity: "waiting" }, { id: "g", activity: "waiting" }]);
  const { api } = p;
  p.api.markSSODone("a");
  assert.strictEqual(api.ssoDoneFirstShow("a"), true);
  assert.strictEqual(api.ssoDoneFirstShow("a"), false, "second build of the same line");
  assert.strictEqual(api.ssoDoneFirstShow("a"), false);
  // another sign-in finishes for the same session: a new line, announced
  api.markSSODone("a");
  assert.strictEqual(api.ssoDoneFirstShow("a"), true);
  // the ✕
  api.dismissSSODone("a");
  assert.strictEqual(api.ssoDoneHeard.has("a"), false);
  api.markSSODone("a");
  assert.strictEqual(api.ssoDoneFirstShow("a"), true);
  // a prune that drops it (the session started working again, or left the list)
  api.markSSODone("g");
  assert.strictEqual(api.ssoDoneFirstShow("g"), true);
  p.box.lastSessions = [{ id: "a", activity: "working" }];
  api.pruneSSODone();
  assert.strictEqual(api.ssoDoneHeard.has("g"), false, "left the list");
  assert.strictEqual(api.ssoDoneHeard.has("a"), false, "took the retry up");
  // a kept line stays heard across polls
  api.markSSODone("a");
  assert.strictEqual(api.ssoDoneFirstShow("a"), true);
  p.box.lastSessions = [{ id: "a", activity: "waiting" }];
  api.pruneSSODone();
  assert.strictEqual(api.ssoDoneFirstShow("a"), false, "still the same line after a poll");
});

// --- Cell.syncStrip: when the pane's strip is rebuilt ------------------------------------
// The method is cut out of tabs.js and run on a stand-in pane.
function paneSync(over) {
  const tabs = read("tabs.js");
  const cut = (head) => {
    const at = tabs.indexOf(head);
    assert.ok(at >= 0, head + " not found");
    let depth = 0;
    for (let i = tabs.indexOf("{", at); i < tabs.length; i++) {
      if (tabs[i] === "{") depth++;
      else if (tabs[i] === "}" && --depth === 0) return tabs.slice(at, i + 1);
    }
    throw new Error("unbalanced braces in " + head);
  };
  const method = cut("  syncStrip() {") + ",\n" + cut("  _replyDraft() {");
  const built = [];
  const desk = require("../static/deskshell.js");
  const box = {
    document: { activeElement: null }, window: { innerWidth: 1440 },
    lastSessions: [], cellTerminal: () => ({ id: "s1" }), needStripModel: desk.needStripModel, stripKey: desk.stripKey, stripHoldKey: desk.stripHoldKey,
    cardExpanded: new Set(), cardPeekCache: new Map(), pendingAnswers: new Set(), pendingSends: new Set(),
    ssoLocalSig: () => "", ssoDoneShown: () => false, positionDrawer: () => {}, replyFocused: false,
    buildNeedStrip: (s, model, onSize, opts) => {
      const n = new Node("div"); n.model = model; n.opts = opts; n.contains = () => false; n.dataset.sid = s.id;
      // The phone's reply field; the store-unlock form's password field (`fld storepass`) is in the strip when a test asks for it, and an
      // unscoped ".fld" finds it FIRST, as in the real DOM (the form sits in the body, before the reply row).
      n.fld = new Node("input"); n.fld.className = "fld";
      n.pw = box.withPassword ? Object.assign(new Node("input"), { className: "fld storepass", value: box.withPassword }) : null;
      n.querySelector = (sel) => {
        if (!(opts && opts.phone)) return null;
        if (sel === ".replystrip .fld") return box.noReplyRow ? null : n.fld;
        if (sel === ".fld") return n.pw || n.fld;
        return null;
      };
      built.push(n); return n;
    },
    mountNeedStrip: (cell, strip) => { (cell._elev || cell.bar).after(strip); },
    focusedCell: null,
    repliesEnabled: true,
  };
  Object.assign(box, over || {});
  const ctx = vm.createContext(box);
  const pane = vm.runInContext("({" + method + "})", ctx);
  const cell = Object.assign(Object.create(pane), {
    el: new Node("div"), bar: new Node("div"), activeTab: null, _strip: null, _needsKey: undefined, _holdSig: undefined,
    dropStrip() { if (this._strip) { this._strip.remove(); this._strip = null; } },
  });
  const host = new Node("div");
  host.appendChild(cell.bar);
  return { box, cell, built, att: att };
}
const WAIT = { id: "s1", name: "s1", activity: "waiting", need: "turn", claude: true, replyable: true, reply_ready: true, summary: "one" };

test("syncStrip: a send in flight keeps its strip, and the first sync after it settles repaints what moved", () => {
  const p = paneSync();
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "nothing moved: no rebuild");
  // The send starts; the poll moves an incidental field (the summary) and the strip would be rebuilt under the button.
  p.box.pendingSends.add("s1");
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "held while the send runs");
  // A different need still replaces it at once, as with a focused field.
  p.box.lastSessions = [{ ...WAIT, need: "ask", ask: "ls", ask_full: "ls -la" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "a new need is not held");
  // Settled: the summary change that was held lands on the next sync.
  p.box.lastSessions = [{ ...WAIT, summary: "three" }];
  p.box.pendingSends.delete("s1");
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 3);
});

// --- the phone's ask strip (#term-ask, mobile-kit Task 7) ----------------------------
test("phone, replies off: the strip says the short reason and builds no button at all", () => {
  const b = body(page({ repliesEnabled: false }), ASK, false, { phone: true });
  assert.strictEqual(b.byClass("peek-why")[0].textContent, ASK_REPLIES_OFF_REASON);
  assert.strictEqual(b.byClass("peek-why").length, 1);
  assert.strictEqual(b.buttons().length, 0, "no Open terminal, no Yes/No, no Reply…");
  // the 80-rune cut ask of #145: still the phone's short line, not the config.json instructions
  const s = { ...ASK, ask: "Bash(" + "x".repeat(74) + "…", ask_full: undefined };
  const c = body(page({ repliesEnabled: false }), s, false, { phone: true });
  assert.strictEqual(c.byClass("peek-why")[0].textContent, ASK_REPLIES_OFF_REASON);
  assert.strictEqual(c.buttons().length, 0);
});

test("phone strip keeps F51 and the prompt-changed rule", () => {
  const p = page();
  const b = body(p, ASK, false, { phone: true });
  const [yes, no] = yesNo(b);
  assert.ok(yes.disabled && no.disabled);
  assert.strictEqual(yes.title, "Expand to see the full command first");
  assert.deepStrictEqual(b.byClass("nacts")[0].buttons().map((x) => x.textContent), ["Yes", "No", "Reply…"]);
  assert.strictEqual(b.byClass("rep").length, 0, "the composer is the reply strip's, not built here");
  assert.strictEqual(b.byClass("peek-why")[0].textContent, "Expand to see the full command first");
  // expanded, but the prompt moved on since it was read: Yes/No disabled with the reason
  const q = page();
  q.box.lastSessions = [ASK];
  q.box.cardExpanded.add("s1"); q.box.cardAskSeen.set("s1", "Bash(git push origin main --old)");
  const e = q.box.renderNeedsBody(ASK, { strip: true, phone: true });
  const [y2, n2] = yesNo(e);
  assert.ok(y2.disabled && n2.disabled);
  assert.strictEqual(e.byClass("peek-why")[0].textContent, "The prompt changed — collapse and expand to review it");
  // expanded and read: live
  const r = body(page(), ASK, true, { phone: true });
  assert.ok(yesNo(r).every((x) => !x.disabled));
  assert.deepStrictEqual(r.byClass("nacts")[0].buttons().map((x) => x.textContent), ["Yes", "No", "Reply…"]);
});

test("phone Reply… opens the reply sheet; none when the session is not claude or replies are off", () => {
  const p = page();
  const opened = [];
  p.box.openReplySheet = (s) => opened.push(s);
  const b = body(p, ASK, false, { phone: true });
  const reply = b.byClass("nacts")[0].buttons().find((x) => x.textContent === "Reply…");
  assert.strictEqual(reply.className, "btn btn-sm");
  reply.onclick({ stopPropagation() {} });
  assert.deepStrictEqual(opened, [ASK]);
  const noClaude = body(page(), { ...ASK, claude: false }, false, { phone: true });
  assert.ok(!noClaude.buttons().some((x) => x.textContent === "Reply…"));
  const off = body(page({ repliesEnabled: false }), ASK, false, { phone: true });
  assert.ok(!off.buttons().some((x) => x.textContent === "Reply…"));
});

test("phone: a turn strip has no composer, Open terminal, Enable or Disallow replies, and no ask why line", () => {
  const turn = { id: "t", name: "t", activity: "waiting", need: "turn", claude: true, replyable: false, summary: "done" };
  const b = body(page(), turn, false, { phone: true });
  assert.deepStrictEqual(b.buttons().map((x) => x.textContent), ["Reply…"]);
  const rep = body(page(), { ...turn, replyable: true }, false, { phone: true });
  assert.deepStrictEqual(rep.buttons().map((x) => x.textContent), ["Reply…"], "no Disallow replies either");
  assert.strictEqual(rep.byClass("rep").length, 0);
});

test("buildNeedStrip on a phone: the body is the phone body, the reply strip is the last row and paints with it", () => {
  const tabs = read("tabs.js");
  const mk = (reply) => {
    const calls = [];
    const box = {
      document: { createElement: (t) => new Node(t) }, cardContent: () => ({}), cardExpanded: new Set(), stripLabel: (l) => l,
      renderNeedsBody: (s, o) => { calls.push(o); return new Node("div"); }, buildReplyStrip: (t) => (reply ? reply(t) : null),
      ResizeObserver: undefined, ssoDoneShown: () => false, ...iconStubs(() => new Node("svg")),
    };
    const ctx = vm.createContext(box);
    new vm.Script(fnSrc(tabs, "buildNeedStrip") + "\nglobalThis.buildNeedStrip = buildNeedStrip;").runInContext(ctx);
    return { build: box.buildNeedStrip, calls };
  };
  const model = { label: "asks", text: "t", tone: "block" };
  let painted = 0;
  const m = mk((t) => { const n = new Node("div"); n.className = "replystrip"; n.tab = t; n._paint = () => { painted++; }; return n; });
  const strip = m.build({ id: "s1" }, model, null, { phone: true, tab: { id: "s1" } });
  assert.strictEqual(JSON.stringify(m.calls), JSON.stringify([{ strip: true, phone: true }]));
  const last = strip.children[strip.children.length - 1];
  assert.strictEqual(last.className, "replystrip");
  assert.strictEqual(last.tab.id, "s1");
  strip._paint();
  assert.strictEqual(painted, 1);
  // no reply strip (a non-claude session, replies off): no row, and _paint is harmless
  const n = mk(null);
  const bare = n.build({ id: "s1" }, model, null, { phone: true, tab: { id: "s1" } });
  assert.strictEqual(bare.byClass("replystrip").length, 0);
  assert.ok(bare._paint === undefined || bare._paint() === undefined, "nothing to paint");
  // the desktop call is today's strip: { strip: true }, no reply row, no _paint
  const d = mk((t) => new Node("div"));
  const desk = d.build({ id: "s1" }, model, null);
  assert.strictEqual(JSON.stringify(d.calls), JSON.stringify([{ strip: true }]));
  assert.strictEqual(desk.children.length, 2, "label + body only");
});

test("phone syncStrip: only the focused cell builds, with the reply tab, through mountNeedStrip", () => {
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true });
  const mounts = [];
  p.box.mountNeedStrip = (cell, strip) => mounts.push([cell, strip]);
  p.box.lastSessions = [WAIT];
  p.box.focusedCell = {}; // another cell
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 0, "an unfocused cell builds nothing on a phone");
  assert.strictEqual(p.cell._strip, null);
  p.box.focusedCell = p.cell;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  assert.strictEqual(JSON.stringify(p.built[0].opts), JSON.stringify({ phone: true, tab: { id: "s1" } }));
  assert.deepStrictEqual(mounts.length, 1);
  assert.strictEqual(mounts[0][0], p.cell);
  assert.strictEqual(mounts[0][1], p.built[0]);
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "stable between polls");
  // focus moves away: the strip is dropped and the key reset, so coming back rebuilds it
  p.box.focusedCell = {};
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null);
  assert.strictEqual(p.cell._needsKey, undefined);
  p.box.focusedCell = p.cell;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2);
});

test("phone: a focused reply field holds a summary-only rebuild", () => {
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  const fld = Object.assign(new Node("input"), { matches: (sel) => sel === ".fld" });
  p.box.document.activeElement = fld;
  p.built[0].contains = (n) => n === fld;
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "held while the reply field has focus");
  p.box.document.activeElement = null;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "lands once focus leaves");
});

test("a focused reply field holds only within one layout: crossing the phone edge rebuilds the strip at once, in the new flavour", () => {
  let phone = false;
  const p = paneSync({ mobileActive: () => phone });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  assert.strictEqual(p.built[0].opts, undefined, "the desktop strip");
  const fld = Object.assign(new Node("input"), { matches: (sel) => sel === ".fld" });
  p.box.document.activeElement = fld;
  p.built[0].contains = (n) => n === fld;
  // same layout, summary only: still held
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "held while the field has focus");
  // desktop -> phone with the field still focused: rebuilt now, as the phone strip
  phone = true;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "the crossing is not held");
  assert.strictEqual(p.built[1].opts.phone, true);
  // phone strip held on its own layout, then phone -> desktop rebuilds as the desktop strip
  p.built[1].contains = (n) => n === fld;
  p.box.lastSessions = [{ ...WAIT, summary: "three" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "held within the phone layout");
  phone = false;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 3, "the crossing back is not held");
  assert.strictEqual(p.built[2].opts, undefined);
});

test("phone: a half-typed reply survives a summary-only rebuild after blur; another session never inherits it; leaving waiting clears it", () => {
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  p.built[0].fld.value = "half"; // typed, then blurred (activeElement is null): the hold does not apply
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "rebuilt");
  assert.strictEqual(p.built[1].fld.value, "half", "the draft carries into the new strip");
  assert.strictEqual(p.built[1].fld.focused, undefined, "nothing is focused for the operator");
  // a send empties the field (buildReplyStrip clears it on 204): nothing to carry
  p.built[1].fld.value = "";
  p.box.lastSessions = [{ ...WAIT, summary: "three" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built[2].fld.value, "");
  // leaving waiting clears: no strip, then waiting again starts empty
  p.built[2].fld.value = "again";
  p.box.lastSessions = [{ ...WAIT, activity: "working", need: "" }];
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null);
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.strictEqual(p.built[3].fld.value, "", "the old draft is gone");
  // another session's strip (the cell now shows s2) does not inherit s1's text
  p.built[3].fld.value = "for s1";
  p.box.cellTerminal = () => ({ id: "s2" });
  p.box.lastSessions = [WAIT, { ...WAIT, id: "s2", name: "s2" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built[4].dataset.sid, "s2");
  assert.strictEqual(p.built[4].fld.value, "", "a different session starts empty");
  // and a draft kept while another cell had focus is not handed to a different session either
  p.built[4].fld.value = "for s2";
  p.box.focusedCell = {};
  p.cell.syncStrip();
  p.box.cellTerminal = () => ({ id: "s1" });
  p.box.focusedCell = p.cell;
  p.cell.syncStrip();
  assert.strictEqual(p.built[5].dataset.sid, "s1");
  assert.strictEqual(p.built[5].fld.value, "");
  p.box.cellTerminal = () => ({ id: "s2" });
  p.cell.syncStrip();
  assert.strictEqual(p.built[6].fld.value, "", "s2's draft went with the s1 build: one draft per cell, for the strip it was typed in");
});

test("phone: a draft typed in an unfocused-away cell's strip comes back when the same session is focused again", () => {
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  p.built[0].fld.value = "half";
  p.box.focusedCell = {};
  p.cell.syncStrip();
  p.cell.syncStrip(); // every poll syncs the unfocused cell again: the stash outlives it
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null);
  p.box.focusedCell = p.cell;
  p.cell.syncStrip();
  assert.strictEqual(p.built[1].fld.value, "half");
  // the session stopped waiting while another cell had focus: nothing comes back
  p.built[1].fld.value = "again";
  p.box.focusedCell = {};
  p.cell.syncStrip();
  p.box.lastSessions = [{ ...WAIT, activity: "working", need: "" }];
  p.cell.syncStrip();
  p.box.lastSessions = [WAIT];
  p.box.focusedCell = p.cell;
  p.cell.syncStrip();
  assert.strictEqual(p.built[2].fld.value, "", "leaving waiting clears the draft even when it happened out of sight");
});

test("desktop: the pane strip carries no reply draft (its composer has its own)", () => {
  const p = paneSync();
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  p.built[0].fld.value = "x";
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built[1].fld.value, "");
});

test("phone draft: only the reply strip's field is carried, never a store-unlock passphrase", () => {
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true, withPassword: "hunter2" });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  p.built[0].fld.value = "half";
  p.box.lastSessions = [{ ...WAIT, summary: "two" }];
  p.cell.syncStrip();
  assert.strictEqual(p.built[1].fld.value, "half", "the reply field's text carries");
  assert.strictEqual(p.built[1].pw.value, "hunter2", "the password field is left as built (the stub builds it with the value); it is not touched");
  p.built[1].pw.value = "typed passphrase";
  // a strip with only a password field (no reply row): no draft, nothing written anywhere
  const q = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true, withPassword: "x", noReplyRow: true });
  q.box.mountNeedStrip = () => {};
  q.box.focusedCell = q.cell;
  q.box.lastSessions = [WAIT];
  q.cell.syncStrip();
  q.built[0].pw.value = "secret";
  q.box.lastSessions = [{ ...WAIT, summary: "two" }];
  q.cell.syncStrip();
  assert.strictEqual(q.built.length, 2);
  assert.strictEqual(q.built[1].fld.value, "", "the passphrase was not stashed into the reply field");
  assert.strictEqual(q.built[1].pw.value, "x", "and the new password field got nothing from the old one");
  assert.strictEqual(q.cell._draft, null);
  // an unfocused cell does not stash it either
  q.box.focusedCell = {};
  q.cell.syncStrip();
  assert.strictEqual(q.cell._draft, null);
});

test("phone SSO strip: Sign in and Copy host command, no Open terminal and no composer even for a replyable session", () => {
  const app = read("app.js");
  const box = {
    document: { createElement: (t) => new Node(t), createTextNode: (t) => Object.assign(new Node("#text"), { own: t }) },
    ensureSSOStatus: () => {}, ssoModel: () => ({ text: "AWS sign-in expired", login: null, command: "aws sso login --profile x", reply: true }),
    ssoNote: (t) => Object.assign(new Node("p"), { own: t }), ssoStarting: new Set(), ssoSignIn: () => {}, copyText: () => {}, showToast: () => {},
    stripOpenButton: () => { const b = new Node("button"); b.textContent = "Open terminal"; return b; },
    openTerminal: () => {}, buildCardComposer: () => { box.composers++; return { form: new Node("form"), why: new Node("span"), refresh() {} }; },
    composers: 0, mobileActive: () => true, window: { innerWidth: 390 }, ssoExpiryText: () => "", ssoTimeLeft: () => "", ssoCodeEl: () => new Node("div"),
  };
  const ctx = vm.createContext(box);
  new vm.Script(fnSrc(app, "renderSSOBody") + "\nglobalThis.renderSSOBody = renderSSOBody;").runInContext(ctx);
  const ph = box.renderSSOBody({ id: "s1", name: "s1" }, { strip: true, phone: true });
  assert.deepStrictEqual(ph.byClass("nacts")[0].buttons().map((b) => b.textContent), ["Sign in", "Copy host command"]);
  assert.strictEqual(box.composers, 0, "the reply strip is the phone's one composer");
  assert.strictEqual(ph.className, "nbody ssocard", "keeps the strip's body layout (nbody dissolves into the strip's grid)");
  // desktop strip: Open terminal and the composer
  const dk = box.renderSSOBody({ id: "s1", name: "s1" }, { strip: true });
  box.mobileActive = () => false;
  assert.deepStrictEqual(dk.byClass("nacts")[0].buttons().map((b) => b.textContent), ["Sign in", "Copy host command", "Open terminal"]);
  assert.strictEqual(box.composers, 1);
});

test("syncStrip: with no need, the kept sign-in line is a strip of its own and goes when the line goes (F63)", () => {
  const p = paneSync();
  const working = { id: "s1", name: "s1", activity: "working", claude: true };
  let done = false;
  p.box.ssoDoneShown = () => done;
  p.box.lastSessions = [working];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 0, "nothing to show");
  assert.strictEqual(p.cell.el.cls.has("needs"), false);
  done = true;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1);
  assert.strictEqual(p.built[0].model, null, "no need: the strip is only the line");
  assert.ok(p.cell._strip, "it is the pane's strip (the drawer sits below it)");
  assert.strictEqual(p.cell.el.cls.has("needs"), false, "the amber frame is the need's");
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "stable between polls");
  done = false;
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null, "✕ or the next working turn removes it");
  // Under a need the same line is a row of that strip: appearing rebuilds it.
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  const n = p.built.length;
  done = true;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, n + 1, "the line appearing moves the key");
  assert.ok(p.built[n].model, "and the need's strip carries it");
});

test("syncStrip: a strip built before /api/meta answers gains the replies-off line once it says off (F50)", () => {
  const ASKING = { id: "s1", name: "s1", activity: "waiting", need: "ask", ask: "Bash(ls)", ask_full: "ls -la", claude: true, replyable: true };
  const p = paneSync({ repliesEnabled: undefined });
  p.box.lastSessions = [ASKING];
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "built while the page has not heard from /api/meta");
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 1, "undefined, polled again: no rebuild");
  // /api/meta answers "off": the strip must be drawn again so renderNeedsBody can add the line.
  p.box.repliesEnabled = false;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "undefined -> false rebuilds the strip");
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 2, "and then it is stable");
  // The other answer still rebuilds too (it did before).
  p.box.repliesEnabled = true;
  p.cell.syncStrip();
  assert.strictEqual(p.built.length, 3);
});

test("syncStrip: a send in flight does not keep a strip whose need has cleared or whose session is gone", () => {
  const p = paneSync();
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.ok(p.cell._strip);
  // The send is out, and the agent starts working on it: no need, so nothing to hold.
  p.box.pendingSends.add("s1");
  p.box.lastSessions = [{ ...WAIT, activity: "working", need: "" }];
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null, "the need cleared: the strip goes even with the send unsettled");
  // And a session that left the list takes it too.
  p.box.pendingSends.delete("s1");
  p.box.lastSessions = [WAIT];
  p.cell.syncStrip();
  assert.ok(p.cell._strip);
  p.box.pendingSends.add("s1");
  p.box.lastSessions = [];
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip, null, "the session is gone: the strip goes");
});

test("#104: buildNeedStrip draws the neutral .is-done strip for a finished turn and for a background turn", () => {
  const src = fnSrc(read("tabs.js"), "buildNeedStrip");
  assert.match(src, /model\.tone === "done" \|\| model\.tone === "background"\) strip\.classList\.add\("is-done"\)/);
});

// --- #104 items 2 and 3: the reply controls read the poll's live copy -----------------------
// The pane's reply strip (tabs.js) builds its gate the way the mobile reply sheet does
// (sheetGateInput): reply_ready decides over the /peek pending flag it froze at its last send.
function stripPage(sessions) {
  const clock = clockFor();
  const toasts = [];
  const posts = [];
  const box = {
    document: { createElement: (t) => new Node(t) },
    window: { innerWidth: 390 }, console, Promise, JSON, Array,
    lastSessions: sessions, repliesEnabled: true, sessionsLoaded: true,
    sendState: peek.sendState, sheetGateInput: peek.sheetGateInput, offerEnableReplies: peek.offerEnableReplies, replyTextError: peek.replyTextError,
    buildEnableRepliesButton: () => new Node("button"),
    showToast: (m, o) => toasts.push({ m, o }),
    fetch: async (url, init) => {
      posts.push({ url, init });
      if (/\/peek$/.test(url)) return { status: 200, json: async () => ({ pending: box.peekPending }) };
      return { status: 204 };
    },
    peekPending: false,
  };
  const ctx = vm.createContext(box);
  new vm.Script(fnSrc(read("tabs.js"), "buildReplyStrip") + "\nglobalThis.buildReplyStrip = buildReplyStrip;").runInContext(ctx);
  globalThis.repliesEnabled = true;
  return { box, toasts, posts, clock };
}
const READY = { id: "s1", name: "s1", claude: true, activity: "waiting", need: "turn", replyable: true, reply_ready: true };

test("#104: the pane strip trusts reply_ready over the pending flag its last /peek left behind", async () => {
  const p = stripPage([READY]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const sendBtn = strip.buttons().find((b) => b.textContent === "send");
  const fld = strip.all((n) => n.tag === "input")[0];
  assert.strictEqual(sendBtn.disabled, false, "open to start with");
  // A /peek that read a tool call in flight a moment ago (stale by the time the poll says ready).
  p.box.peekPending = true;
  fld.value = "go ahead";
  await sendBtn.onclick();
  assert.deepStrictEqual(p.toasts.map((t) => t.m), ["Sent"], "the message was sent, not refused for the stale flag");
  strip._paint();
  assert.strictEqual(sendBtn.disabled, false, "the repaint keeps it open");
});

test("#104: the pane strip still closes on an ask", () => {
  const ask = stripPage([{ ...READY, need: "ask" }]);
  const a = ask.box.buildReplyStrip({ id: "s1" });
  assert.strictEqual(a.buttons().find((b) => b.textContent === "send").disabled, true);
});

test("#104: on a server without reply_ready the /peek pending flag still refuses a send and keeps the strip closed", async () => {
  const p = stripPage([{ ...READY, reply_ready: undefined }]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const sendBtn = strip.buttons().find((b) => b.textContent === "send");
  const fld = strip.all((n) => n.tag === "input")[0];
  assert.strictEqual(sendBtn.disabled, false, "open until /peek says a tool call is in flight");
  p.box.peekPending = true;
  fld.value = "go ahead";
  await sendBtn.onclick();
  assert.deepStrictEqual(p.toasts.map((t) => t.m), ["Session is inside a tool call. Open the tab to answer it."]);
  assert.strictEqual(p.posts.filter((x) => /\/message$/.test(x.url)).length, 0, "nothing was sent");
  strip._paint();
  assert.strictEqual(sendBtn.disabled, true, "the repaint stays closed");
});

test("#104: the pane strip closes as ended when a loaded list no longer has its session", () => {
  const p = stripPage([READY]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  p.box.lastSessions = [];
  strip._paint();
  const sendBtn = strip.buttons().find((b) => b.textContent === "send");
  assert.strictEqual(sendBtn.disabled, true);
  assert.match(sendBtn.title, /ended/);
});

test("#104: the card composer reads the poll's live session, not the copy it was built with", () => {
  const p = page();
  const built = { ...TURN, replyable: false, reply_ready: false };
  p.box.lastSessions = [built];
  const c = p.box.buildCardComposer(built);
  c.refresh();
  const [input, send] = c.form.children;
  assert.strictEqual(send.disabled, true, "closed: replies are off for this session");
  // The next poll hands back a fresh object: the opt-in landed and the server is ready.
  p.box.lastSessions = [{ ...TURN, replyable: true, reply_ready: true }];
  c.refresh();
  assert.strictEqual(send.disabled, false, "open on the live copy's replyable");
  assert.strictEqual(input.disabled, false);
  // And an ask that arrives on the live copy closes it again.
  p.box.lastSessions = [{ ...TURN, replyable: true, reply_ready: undefined, need: "ask" }];
  c.refresh();
  assert.strictEqual(send.disabled, true, "closed on the live copy's ask");
});

// --- V3 (verifier row 4): a phone has no hover, so a reply row that is shut says nothing about why --------------------
// design 6.1.2: one answer area on screen, never two strips with competing buttons. The phone's reply row (1 2 3, field, send)
// is drawn only while the gate (sendState) is open; shut, it is `hidden` (the field and its text stay in the node, so a
// draft survives the row coming back) and Yes/No are the one answer. The Enable replies button is the one control a shut
// row can still offer: it keeps the row up.
const ASKING = { ...READY, need: "ask", reply_ready: false };
const rowParts = (strip) => ({
  digits: strip.buttons().filter((b) => /^[123]$/.test(b.textContent)),
  fld: strip.all((n) => n.tag === "input")[0],
  send: strip.buttons().find((b) => b.textContent === "send"),
});

test("V3: a tool-call ask shuts the phone's reply row: the row and its controls are hidden, still disabled", () => {
  const p = stripPage([ASKING]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const { digits, fld, send } = rowParts(strip);
  assert.strictEqual(strip.hidden, true, "the row is not drawn");
  assert.strictEqual(digits.length, 3);
  for (const n of [...digits, fld, send]) { assert.strictEqual(n.hidden, true); assert.strictEqual(n.disabled, true); }
});

test("V3: an open gate draws the row as before, and the row follows the gate from the poll without a rebuild", () => {
  const p = stripPage([READY]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const { digits, fld, send } = rowParts(strip);
  assert.strictEqual(!!strip.hidden, false);
  for (const n of [...digits, fld, send]) { assert.strictEqual(!!n.hidden, false); assert.strictEqual(n.disabled, false); }
  p.box.lastSessions = [ASKING];
  strip._paint();
  assert.strictEqual(strip.hidden, true, "a tool call shuts it");
  p.box.lastSessions = [READY];
  strip._paint();
  assert.strictEqual(!!strip.hidden, false, "the turn ended: it is back");
  for (const n of [...digits, fld, send]) assert.strictEqual(!!n.hidden, false);
});

test("V3: the text typed in the field survives the row going away and coming back", () => {
  const p = stripPage([READY]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const { fld } = rowParts(strip);
  fld.value = "half a reply";
  p.box.lastSessions = [ASKING];
  strip._paint();
  assert.strictEqual(strip.hidden, true);
  assert.strictEqual(fld.value, "half a reply", "the hidden field keeps its text");
  p.box.lastSessions = [READY];
  strip._paint();
  assert.strictEqual(fld.value, "half a reply");
  assert.strictEqual(!!fld.hidden, false);
});

test("V3: a session that does not take replies keeps the row for Enable replies alone (the dead controls are not drawn)", () => {
  const p = stripPage([{ ...READY, replyable: false, reply_ready: false }]);
  const enable = new Node("button");
  p.box.buildEnableRepliesButton = () => enable;
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const { digits, fld, send } = rowParts(strip);
  assert.strictEqual(!!strip.hidden, false, "Enable replies is the one live control: the row stays");
  assert.strictEqual(!!enable.hidden, false);
  for (const n of [...digits, fld, send]) assert.strictEqual(n.hidden, true);
});

test("V3: a send in flight keeps the row drawn (the controls are closed by `sending`, not by the gate)", async () => {
  const p = stripPage([READY]);
  const strip = p.box.buildReplyStrip({ id: "s1" });
  const { digits, fld, send } = rowParts(strip);
  fld.value = "go";
  let release;
  p.box.fetch = (url) => (/\/peek$/.test(url)
    ? new Promise((r) => { release = () => r({ status: 200, json: async () => ({ pending: false }) }); })
    : Promise.resolve({ status: 204 }));
  const sending = send.onclick();
  assert.strictEqual(!!strip.hidden, false, "mid-send the row stays up");
  for (const n of [...digits, fld, send]) { assert.strictEqual(!!n.hidden, false); assert.strictEqual(n.disabled, true); }
  release();
  await sending;
});

test("V3: phone.css draws a hidden reply row as nothing (.replystrip and .btn set display, which beats [hidden])", () => {
  const css = read("phone.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const sels = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(css))) if (/display\s*:\s*none/.test(m[2])) sels.push(...m[1].split(",").map((x) => x.trim()));
  assert.ok(sels.includes("#term-ask .needstrip .replystrip[hidden]"), "the row");
  assert.ok(sels.includes("#term-ask .needstrip .replystrip > [hidden]"), "its controls");
});

// The draft the phone carries across a rebuild, with the real reply row: typed while a turn waits, the session enters a tool
// call (the row goes), the ask is answered and the turn is back (the row returns): the same text, for the same session only.
test("V3: syncStrip carries the draft through a shut-row build and back, never to another session", () => {
  const sessions = [READY];
  const sp = stripPage(sessions);
  const p = paneSync({ window: { innerWidth: 390 }, mobileActive: () => true });
  p.box.mountNeedStrip = () => {};
  p.box.focusedCell = p.cell;
  p.box.buildNeedStrip = (s, model, onSize, opts) => {
    const n = new Node("div"); n.model = model; n.dataset.sid = s.id; n.contains = () => false;
    sp.box.lastSessions = p.box.lastSessions;
    const row = sp.box.buildReplyStrip({ id: s.id });
    n.append(row);
    n.querySelector = (sel) => (sel === ".replystrip .fld" ? row.all((x) => x.tag === "input")[0] : null);
    n.row = row;
    p.built.push(n); return n;
  };
  p.box.lastSessions = [READY];
  p.cell.syncStrip();
  const first = p.cell._strip;
  assert.strictEqual(!!first.row.hidden, false);
  first.querySelector(".replystrip .fld").value = "half";
  p.box.lastSessions = [{ ...READY, need: "ask", reply_ready: false, ask: "Bash(go test)", ask_full: "Bash(go test)" }];
  p.cell.syncStrip();
  const shut = p.cell._strip;
  assert.notStrictEqual(shut, first, "the ask moved the key: rebuilt");
  assert.strictEqual(shut.row.hidden, true, "no reply row while the ask closes it");
  assert.strictEqual(shut.querySelector(".replystrip .fld").value, "half", "the draft is in the hidden field");
  p.box.lastSessions = [{ ...READY, summary: "two" }];
  p.cell.syncStrip();
  const back = p.cell._strip;
  assert.strictEqual(!!back.row.hidden, false);
  assert.strictEqual(back.querySelector(".replystrip .fld").value, "half", "back with the row");
  // another session never inherits it
  p.box.cellTerminal = () => ({ id: "s2" });
  p.box.lastSessions = [READY, { ...READY, id: "s2", name: "s2" }];
  p.cell.syncStrip();
  assert.strictEqual(p.cell._strip.dataset.sid, "s2");
  assert.strictEqual(p.cell._strip.querySelector(".replystrip .fld").value, "", "a different session starts empty");
});
