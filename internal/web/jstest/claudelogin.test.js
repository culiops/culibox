"use strict";
// claudelogin.js: the card of a Host session whose Claude login was refused (need "login"). The pure part is required; the page part runs
// in a vm with the real attention.js, claudelogin.js and app.js's renderNeedsBody and restartSessionRun, cut out by name.
const { test } = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const att = require("../static/attention.js");
const { claudeLoginCard } = require("../static/claudelogin.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");
function fnSrc(name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(APP);
  assert.ok(m, name + " not found");
  let depth = 0;
  for (let i = APP.indexOf("{", APP.indexOf(")", m.index)); i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return APP.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}
const tick = () => new Promise((r) => setImmediate(r));
const refused = (over) => ({ id: "c1", name: "api", activity: "waiting", need: "login", saved_token: "saved", claude: true, runtime: "host", agent_prompt: true, ...over });
const acts = (c) => c.acts.map((a) => a.act + ":" + a.label);

const TOKEN = "Use the token you saved (new Host sessions will use it too)";

test("the card says what happened and offers what can work", () => {
  const card = (saved_token, over) => claudeLoginCard(refused({ saved_token, ...over }));
  const EXPIRED = "The Claude login on this machine has expired. ";
  assert.strictEqual(card("saved").text, EXPIRED + TOKEN + ", or log in again.");
  assert.deepStrictEqual(acts(card("saved")), ["token:Use the saved token", "login:Log in"]);
  assert.strictEqual(card("locked").text, EXPIRED + "Unlock the store to use the token you saved, or log in again.");
  assert.deepStrictEqual(acts(card("locked")), ["unlock:Unlock…", "login:Log in"]);
  assert.strictEqual(card("refused").text, "Claude refused the token you saved. Replace it in Agent accounts, then start a new session.");
  assert.deepStrictEqual(acts(card("refused")), ["accounts:Agent accounts"], "a login typed there changes nothing: the token still wins in that session");
  for (const none of ["none", undefined, "", "something new"]) {
    assert.strictEqual(card(none).text, EXPIRED + "Log in again.", String(none));
    assert.deepStrictEqual(acts(card(none)), ["login:Log in"], String(none));
  }
  // The other ways a login does not work have their own first sentence.
  assert.strictEqual(card("saved", { login_refused: "refused" }).text, "Claude refused the login on this machine. " + TOKEN + ", or log in again.");
  assert.strictEqual(card("saved", { login_refused: "none" }).text, "Claude is not logged in on this machine. " + TOKEN + ", or log in.");
  assert.strictEqual(card("none", { login_refused: "none" }).text, "Claude is not logged in on this machine. Log in.");
});

test("until CuliBox knows what was refused the card blames nothing and offers nothing", () => {
  const c = claudeLoginCard(refused({ saved_token: "checking" }));
  assert.strictEqual(c.text, "Claude could not sign in. Checking which login this session uses\u2026");
  assert.deepStrictEqual(acts(c), []);
  const u = claudeLoginCard(refused({ saved_token: "unknown" }));
  assert.strictEqual(u.text, "Claude could not sign in, and did not say which login this session uses. Log in again.");
  assert.deepStrictEqual(acts(u), ["login:Log in"]);
});

test("what was refused is not the login: the card names it, and the saved token is not offered", () => {
  const other = (kind, name, where, over) => claudeLoginCard(refused({ saved_token: "other", login_other: { kind, name, where }, ...over }));
  const at = "~/.claude/settings.json";
  for (const [c, text] of [
    [other("api_key", "ANTHROPIC_API_KEY", at, { login_refused: "key" }), "Claude refused an API key, not your Claude login. This session uses ANTHROPIC_API_KEY in ~/.claude/settings.json. Replace or remove it, then start a new session."],
    [other("api_key", undefined, undefined, { login_refused: "key" }), "Claude refused an API key, not your Claude login. Replace or remove it, then start a new session."],
    [other("key_helper", "apiKeyHelper", at), "Claude refused the key of a key helper, not your Claude login. This session uses apiKeyHelper in ~/.claude/settings.json. Fix or remove it, then start a new session."],
    [other("token", "ANTHROPIC_AUTH_TOKEN", at), "Claude refused a token from your settings, not your Claude login. This session uses ANTHROPIC_AUTH_TOKEN in ~/.claude/settings.json. Replace or remove it, then start a new session."],
    [other("provider", "CLAUDE_CODE_USE_BEDROCK", at), "Another provider refused this session, not your Claude login. This session uses CLAUDE_CODE_USE_BEDROCK in ~/.claude/settings.json. Fix or remove it, then start a new session."],
  ]) {
    assert.strictEqual(c.text, text);
    assert.deepStrictEqual(acts(c), [], "neither the token nor a login wins over it");
  }
  const EXPIRED = "The Claude login on this machine has expired. ";
  for (const [c, text] of [
    [other("route", "ANTHROPIC_BASE_URL", "this folder's .claude/settings.json"), EXPIRED + "Log in again. The saved token is not offered: ANTHROPIC_BASE_URL in this folder's .claude/settings.json can send it to another address."],
    [other("unknown", "", at), EXPIRED + "Log in again. The saved token is not offered: CuliBox could not check ~/.claude/settings.json for another address."],
    [other("unknown", "CLAUDE_CONFIG_DIR", "your login shell's startup files"), EXPIRED + "Log in again. The saved token is not offered: CLAUDE_CONFIG_DIR in your login shell's startup files picks the folder Claude uses, so CuliBox could not check where the token would go."],
    [other("unknown"), EXPIRED + "Log in again. The saved token is not offered: CuliBox does not know this way to sign in."],
    [other("something new"), EXPIRED + "Log in again. The saved token is not offered: CuliBox does not know this way to sign in."],
    [claudeLoginCard(refused({ saved_token: "other" })), EXPIRED + "Log in again. The saved token is not offered: CuliBox does not know this way to sign in."],
  ]) {
    assert.strictEqual(c.text, text);
    assert.deepStrictEqual(acts(c), ["login:Log in"]);
  }
});

// Claude asks whether to use a key from the environment. After a No it uses the login and still names the key as its way in, so only
// the words of the refusal tell which of the two was refused.
test("a session with an API key it may not use can log in again", () => {
  const key = { saved_token: "other", login_refused: "expired" };
  const c = claudeLoginCard(refused({ ...key, login_other: { kind: "api_key", name: "ANTHROPIC_API_KEY", where: "~/.claude/settings.json" } }));
  assert.strictEqual(c.text, "Claude could not sign in. This session has an API key, ANTHROPIC_API_KEY in ~/.claude/settings.json. If you told Claude not to use it, log in again. If not, replace or remove the key, then start a new session.");
  assert.deepStrictEqual(acts(c), ["login:Log in"]);
  assert.strictEqual(claudeLoginCard(refused({ ...key, login_other: { kind: "api_key" } })).text,
    "Claude could not sign in. This session has an API key. If you told Claude not to use it, log in again. If not, replace or remove the key, then start a new session.");
  // The key is gone from the settings since, or was the Console login's own.
  assert.strictEqual(claudeLoginCard(refused({ login_refused: "key" })).text, "Claude refused an API key. " + TOKEN + ", or log in again.");
});

test("on the phone a locked store is unlocked in the banner, as the store card says", () => {
  const c = claudeLoginCard(refused({ saved_token: "locked" }), { phone: true });
  assert.strictEqual(c.text, "The Claude login on this machine has expired. Unlock the store in the banner at the top of the page to use the token you saved, or log in again.");
  assert.deepStrictEqual(acts(c), ["login:Log in"]);
});

test("the token button says that it is not only for this session", () => {
  const a = claudeLoginCard(refused()).acts[0];
  assert.match(a.title, /same conversation/);
  assert.match(a.title, /New Host sessions/);
  assert.match(a.title, /Use my login again in Agent accounts/, "a new login can look the same to Claude Code");
});

// --- the page ----------------------------------------------------------------
function page(over) {
  const out = { toasts: [], opened: [], typed: [], posts: [], closed: [], settings: [], unlock: 0, focus: 0, held: 0, pending: [] };
  const doc = {};
  doc.createElement = (t) => new Node(t, doc);
  const term = { id: "c1", sendText: (t) => { out.typed.push(t); return true; }, grabFocus: () => { out.focus++; }, term: { scrollToBottom() {} } };
  const box = Object.assign({
    console, Promise, Set, Map, Object, JSON, Date, document: doc, window: { innerWidth: 1440 },
    showToast: (m, o) => out.toasts.push([m, o]), pendingToast: (m) => { out.pending.push(m); return () => out.pending.push("done"); },
    openTerminal: (id) => out.opened.push(id), terminalTabFor: () => box.term, term,
    svConnected: () => box.connected, connected: true, insertViewState: () => ({}), insertVisible: () => ({ ok: box.visible }), visible: true, svHoldEnter: () => { out.held++; },
    storeFocusField: () => { out.unlock++; }, openSettings: (t) => out.settings.push(t), closeDrawerFor() {},
    renderSSOBody: () => assert.fail("not a sign-in card"), renderStoreBody: () => assert.fail("not a store card"),
    // restartSessionRun's surroundings
    replyDrafts: new Map(), keptNew: new Set(), keysHeld: () => () => null, keysBack() {}, cells: [], // and what it moves with it, once a kept reply is there (#489)
    endedMark: (m, id) => m.add(id), endedByMe: new Set(), restartedByMe: new Set(), ACTION_SLOW_TIMEOUT_MS: 1,
    postSessionAction: async (id, action) => { out.posts.push(id + " " + action); return box.answer(); },
    answer: () => ({ ok: true, status: 201, json: async () => ({ id: "c2", name: "api", signed_in: "token" }) }),
    refreshSessions: async () => {}, refreshStore: () => { out.unlock += 100; }, closeTerminal: (id) => out.closed.push(id), dockHolding: () => null, mobileActive: () => false,
    shellDockRename() {}, dockShellBesideParent: () => false, restartNotice: () => "", spawnRefusedNeedsCopy: () => false, spawnRefusedUnavailable: () => false,
    dkRestartNamed: () => false, spawnRefusedBoxUnavailable: () => false, spawnRefusedNotShared: () => false, actionFailText: (a, st) => a + " failed (" + st + ")",
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const src of [read("attention.js"), read("claudelogin.js"), fnSrc("stripOpenButton"), fnSrc("renderNeedsBody"), fnSrc("restartSessionRun")]) new vm.Script(src).runInContext(ctx);
  const card = (s, o) => ctx.renderNeedsBody(s || refused(), Object.assign({ strip: true }, o));
  const press = (b, label) => { const x = b.querySelectorAll("button").find((n) => n.textContent === label); assert.ok(x, label + " not on the card"); return x.onclick({ stopPropagation() {} }); };
  return { box, ctx, out, card, press };
}

test("the strip draws the sentence and the buttons, on the desktop and the phone", () => {
  const p = page();
  for (const o of [{}, { phone: true }]) {
    const b = p.card(refused(), o);
    assert.strictEqual(b.querySelector(".storetxt").textContent, claudeLoginCard(refused(), o).text);
    assert.deepStrictEqual(b.querySelectorAll("button").map((x) => x.textContent), ["Use the saved token", "Log in"]);
    assert.deepStrictEqual(b.querySelectorAll("button").map((x) => x.className), ["btn btn-sm pri", "btn btn-sm"], "the first one is the way on");
  }
});

test("a card with nothing to press draws its sentence only", () => {
  const p = page();
  const b = p.card(refused({ saved_token: "checking" }));
  assert.strictEqual(b.querySelectorAll("button").length, 0);
  assert.strictEqual(b.querySelector(".storetxt").textContent, "Claude could not sign in. Checking which login this session uses\u2026");
  assert.strictEqual(b.querySelector(".nacts"), null, "no empty row");
});

test("Use the saved token: one request, the new session takes the tab's place, and the page says what changed", async () => {
  const p = page();
  const b = p.card();
  const run = p.press(b, "Use the saved token");
  p.press(b, "Use the saved token");                 // a second press
  p.press(p.card(), "Use the saved token");          // and one on a strip drawn again meanwhile
  assert.strictEqual(p.card().querySelectorAll("button")[0].disabled, true, "a strip drawn again shows that it runs");
  await run;
  assert.deepStrictEqual(p.out.posts, ["c1 use-saved-token"]);
  assert.deepStrictEqual(p.out.pending, ["Restarting api with the saved token…", "done"]);
  assert.deepStrictEqual([p.out.closed, p.out.opened], [["c1"], ["c2"]]);
  assert.deepStrictEqual(p.out.toasts, [["api goes on with the saved token. New Host sessions use it too, until you log in again or press Use my login again in Agent accounts.", undefined]]);
  assert.strictEqual(p.card().querySelectorAll("button")[0].disabled, false);
});

test("Use the saved token: the page says what the session really signed in with", async () => {
  for (const [signed_in, msg, opts] of [
    ["new_login", "You have logged in since, so api goes on with your login. The saved token was not needed.", undefined],
    ["own_login", "api started again, but not with the saved token. Check it in Agent accounts.", { error: true }],
    ["", "api started again, but not with the saved token. Check it in Agent accounts.", { error: true }],
  ]) {
    const p = page({ answer: () => ({ ok: true, status: 201, json: async () => ({ id: "c2", name: "api", signed_in }) }) });
    await p.press(p.card(), "Use the saved token");
    // The options cross a vm boundary: compare their JSON.
    assert.strictEqual(JSON.stringify(p.out.toasts), JSON.stringify([[msg, opts]]), signed_in);
    assert.deepStrictEqual(p.out.opened, ["c2"]);
  }
});

test("Restart on the installed version: a refusal before the agent ended is no failure, one after it is", async () => {
  const s = { id: "c1", name: "api", agent_update: "2.1.358" };
  for (const [body, says, kind] of [
    [{ error: "the agent is working or waits for your answer; try again when its turn has ended" }, "The agent is working or waits for your answer; try again when its turn has ended", "warn"],
    [{ error: "its conversation is open in another session", code: "conversation_open", session_id: "c9" }, "Restart failed: its conversation is open in another session", "error"],
  ]) {
    const p = page({ answer: () => ({ ok: false, status: 409, json: async () => body }), PS_LEFT_LINK: "" });
    await p.ctx.restartSessionRun(s, "update-agent");
    assert.strictEqual(p.out.toasts.length, 1);
    assert.strictEqual(p.out.toasts[0][0], says);
    assert.strictEqual(p.out.toasts[0][1][kind], true);
    assert.strictEqual(!!p.out.toasts[0][1].link, kind === "error", "the way to the other session");
  }
  const p = page({ answer: () => ({ ok: true, status: 201, json: async () => ({ id: "c2", name: "api", start_notice: "Permission mode is Manual now." }) }) });
  await p.ctx.restartSessionRun(s, "update-agent");
  assert.deepStrictEqual(p.out.toasts.map((x) => x[0]), ["api restarted on the installed version, in the same conversation.", "Permission mode is Manual now."]);
});

test("Use the saved token refused: the server's sentence, nothing is claimed, and the button works again", async () => {
  for (const [status, body, says] of [
    [409, { error: "this session's login was not refused, so nothing was changed" }, "Restart failed: this session's login was not refused, so nothing was changed"],
    [503, { error: "CuliBox could not record this", code: "audit_unavailable" }, "Restart failed: CuliBox could not record this"],
    [502, {}, "restart failed (502)"],
  ]) {
    const p = page({ answer: () => ({ ok: false, status, json: async () => body }) });
    const b = p.card();
    await p.press(b, "Use the saved token");
    assert.deepStrictEqual(p.out.toasts.map((t) => t[0]), [says]);
    assert.deepStrictEqual([p.out.closed, p.out.opened], [[], []], "the session's tab stays");
    assert.strictEqual(b.querySelectorAll("button")[0].disabled, false);
    assert.strictEqual(p.box.endedByMe.size, 0);
  }
});

test("Log in types /login at the session's prompt and leaves Enter to the person", () => {
  const p = page();
  p.press(p.card(), "Log in");
  assert.deepStrictEqual(p.out.typed, ["/login"]);
  assert.deepStrictEqual(p.out.opened, ["c1"], "its terminal is brought up first");
  assert.strictEqual(p.out.focus, 1);
  assert.strictEqual(p.out.held, 1, "the Enter that pressed the button does not send it");
  assert.deepStrictEqual(p.out.toasts.map((t) => t[0]), ["/login is at api's prompt. Press Enter to log in."]);
});

test("Log in pressed twice types it once; with no terminal to type in it says what to type", () => {
  const p = page();
  const b = p.card();
  p.press(b, "Log in");
  p.press(b, "Log in");
  p.press(p.card(), "Log in");
  assert.deepStrictEqual(p.out.typed, ["/login"]);
  for (const over of [{ connected: false }, { visible: false }, { terminalTabFor: () => null }]) {
    const q = page(over);
    q.press(q.card(), "Log in");
    assert.deepStrictEqual(q.out.typed, []);
    assert.deepStrictEqual(q.out.toasts.map((t) => t[0]), ["Type /login in api, then press Enter."]);
  }
});

test("Unlock… goes to the passphrase field, Agent accounts to that page", () => {
  const p = page();
  p.press(p.card(refused({ saved_token: "locked" })), "Unlock…");
  assert.strictEqual(p.out.unlock, 1);
  p.press(p.card(refused({ saved_token: "refused" })), "Agent accounts");
  assert.deepStrictEqual(p.out.settings, ["accounts"]);
});

test("the need is told apart from a question of the agent, wherever a session is drawn", () => {
  const s = refused();
  assert.strictEqual(att.needsYou(refused({ activity: "idle" })), true);
  assert.strictEqual(att.attentionClass(refused({ activity: "idle" })), "block");
  assert.strictEqual(att.needLabel(s), "Claude login");
  assert.deepStrictEqual(att.sessionDot(s), { cls: "dot waiting", title: "Claude login needed" });
  assert.deepStrictEqual(att.sessionDot(refused({ activity: "idle" })), { cls: "dot waiting", title: "Claude login needed" });
  const c = att.cardContent(refused({ replyable: true, summary: "Please run /login" }));
  assert.deepStrictEqual([c.login, c.ask, c.reply, c.enableReplies], [true, false, false, false]);
  const { rowClasses } = require("../static/sessionrow.js");
  assert.deepStrictEqual(rowClasses(refused({ activity: "idle" }), {}), ["srow", "needs"]);
  const { needStripModel, stripLabel, stripKey } = require("../static/deskshell.js");
  assert.strictEqual(stripLabel(needStripModel(s).label), "Claude login");
  assert.notStrictEqual(stripKey(s, "terminal", true), stripKey(refused({ saved_token: "locked" }), "terminal", true), "unlocking the store draws the strip again");
  const { rowSig } = require("../static/reconcile.js");
  const drawn = refused({ saved_token: "other", login_other: { kind: "api_key", name: "ANTHROPIC_API_KEY", where: "a" } });
  for (const [what, next] of [["how it was refused", { login_refused: "none" }], ["what was", { login_other: { kind: "api_key", name: "ANTHROPIC_API_KEY", where: "b" } }]]) {
    assert.notStrictEqual(stripKey(drawn, "terminal", true), stripKey({ ...drawn, ...next }, "terminal", true), "the strip: " + what);
    assert.notStrictEqual(rowSig(drawn, {}), rowSig({ ...drawn, ...next }, {}), "the row: " + what);
  }
});

test("claudelogin.js is on the page, after what it reads at load", () => {
  const html = read("index.html");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("claudelogin.js") > 0 && at("claudelogin.js") < at("app.js"));
});
