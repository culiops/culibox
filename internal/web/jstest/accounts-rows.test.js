"use strict";
// Agent accounts rows (#384): on the desktop page "Paste a setup-token (for boxes)" is each claude account's first action and
// the `default` row says boxes cannot use its login; the phone keeps today's token line and gets only the default row's line.
// The real accounts.js runs in a vm over the shared fake DOM; the page globals it leans on are stubs that record their calls.
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const SRC = fs.readFileSync(path.join(__dirname, "..", "static", "accounts.js"), "utf8");
const A = require("../static/accounts.js");

const WORDS = {
  paste: "Paste a setup-token (for boxes)",
  line: "Boxes cannot use this login.",
  action: "Set up a token for boxes",
};

// One page. asPage: the desktop Settings page (#settings-modal.as-page); else the phone's modal. store: the encrypted store state.
function page({ asPage, store }) {
  const doc = { readyState: "loading", addEventListener() {} };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  const modal = new Node("div", doc);
  modal.className = asPage ? "as-page" : "";
  doc.getElementById = (id) => (id === "settings-modal" ? modal : null);
  const box = {
    console, Array, Object, Math, Date, JSON, Promise, document: doc, ...iconStubs(() => new Node("svg", doc)),
    renderRateLimitsInto: () => 0,
    BOX_LOGIN_PROFILE: "claude",
    storeState: store,
    mounts: [], log: [], notes: [],
    boxLoginMount: (host, opts) => { box.mounts.push({ host, opts }); },
  };
  vm.createContext(box);
  new vm.Script(SRC, { filename: "accounts.js" }).runInContext(box);
  // The page's own list loader and note line are replaced after the script, so acctRow reaches the stubs through the globals.
  box.loadAccounts = async () => { box.log.push("loadAccounts"); };
  box.setAcctNote = (msg) => { box.log.push("note"); box.notes.push(msg); };
  return box;
}

const all = (n, sel) => Array.from(n.querySelectorAll(sel));
const buttons = (n) => all(n, "button");
const labels = (n) => buttons(n).map((b) => b.textContent);
const WORK = { name: "work", provider: "claude", login_state: "logged_in", config_dir: "/h/.claude-work" };
const DEFAULT = { name: "default", default: true, provider: "claude", login_state: "logged_in", config_dir: "/h/.claude" };

test("desktop page: a claude account without a token offers Paste a setup-token first, as a secondary", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const li = box.acctRow(WORK, null, 0);
  assert.equal(A.ACCT_PASTE_LABEL, WORDS.paste);
  const kids = li.children.map((c) => c.className);
  assert.deepEqual(kids, ["acct-head", "acct-meters", "acct-token", "acct-actions"], "the token line comes before the actions row");
  const line = li.children[2];
  const btns = buttons(line);
  assert.equal(btns.length, 1);
  assert.equal(btns[0].textContent, WORDS.paste);
  assert.equal(btns[0].className, "btn", "secondary: the page head's Add account stays the view's one primary");
  assert.equal(all(li, "input").filter((i) => i.type === "password").length, 0, "no inline paste field: the shared component draws it on click");
  const login = buttons(li.children[3]).find((b) => b.textContent === A.ACCT_LOGIN_LABEL);
  assert.ok(login, "the actions row keeps the Log in button");
  assert.equal(login.title, A.ACCT_LOGIN_TITLE);
  assert.equal(li.querySelector(".acct-meta").textContent, "claude · " + A.acctLoginText("logged_in") + " · /h/.claude-work");
  assert.match(li.querySelector(".acct-meta").textContent, /^claude · logged in on this machine \(Host only\) · /);

  btns[0].click();
  assert.equal(box.mounts.length, 1);
  assert.equal(box.mounts[0].host, line);
  assert.equal(box.mounts[0].opts.account, "work");
  assert.equal(box.mounts[0].opts.rememberFor, "claude");
  assert.equal(typeof box.mounts[0].opts.onSaved, "function");
  assert.equal(typeof box.mounts[0].opts.onCancel, "function");
  // Cancel draws the line again, with the Paste button.
  line.replaceChildren();
  box.mounts[0].opts.onCancel();
  assert.deepEqual(labels(line), [WORDS.paste]);
});

test("desktop page: Replace token opens the same component", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const li = box.acctRow({ ...WORK, login_state: "token", token_secret: "ACCT_WORK_TOKEN" }, null, 0);
  const line = li.children[2];
  assert.equal(line.className, "acct-token");
  assert.equal(line.querySelector(".acct-token-state").textContent, "Token saved");
  assert.deepEqual(labels(line), ["Replace token", "Remove token"]);
  buttons(line).find((b) => b.textContent === "Replace token").click();
  assert.equal(box.mounts.length, 1);
  assert.equal(box.mounts[0].host, line);
  assert.equal(box.mounts[0].opts.account, "work");
  assert.equal(box.mounts[0].opts.rememberFor, "claude");
  line.replaceChildren();
  box.mounts[0].opts.onCancel();
  assert.deepEqual(labels(line), ["Replace token", "Remove token"], "Cancel puts the Token saved line back");
});

test("phone: today's token line ('Open Credentials' with no store, the paste field with one), the new Log in label, no Paste button", () => {
  for (const [store, wantBtn, wantField] of [[{ initialized: false }, "Open Credentials", false], [{ initialized: true }, "Save token", true]]) {
    const box = page({ asPage: false, store });
    const li = box.acctRow(WORK, null, 0);
    assert.deepEqual(li.children.map((c) => c.className), ["acct-head", "acct-meters", "acct-actions", "acct-token"], "the token line stays after the actions");
    const ls = labels(li);
    assert.ok(ls.includes(wantBtn), wantBtn);
    assert.ok(ls.includes(A.ACCT_LOGIN_LABEL), "the renamed Log in button");
    assert.ok(!ls.includes(WORDS.paste), "no Paste button on the phone");
    assert.equal(all(li, "input").filter((i) => i.type === "password").length, wantField ? 1 : 0);
    if (wantField) assert.equal(buttons(li.children[3])[0].className, "btn pri", "the modal keeps its primary");
    assert.equal(box.mounts.length, 0);
  }
});

test("the default row says boxes cannot use its login; only the desktop page offers Set up a token for boxes", () => {
  assert.equal(A.ACCT_DEFAULT_LINE, WORDS.line);
  assert.equal(A.ACCT_DEFAULT_ACTION, WORDS.action);

  const desk = page({ asPage: true, store: { initialized: true } });
  const li = desk.acctRow(DEFAULT, null, 0);
  const hint = li.querySelector("p.hint");
  assert.ok(hint, "a p.hint");
  assert.equal(hint.textContent, WORDS.line);
  const btn = buttons(li).find((b) => b.textContent === WORDS.action);
  assert.ok(btn, "the page offers the action");
  assert.equal(btn.className, "btn");
  btn.click();
  assert.equal(desk.mounts.length, 1);
  assert.ok(li.contains(desk.mounts[0].host), "the slot is inside the row");
  assert.equal(desk.mounts[0].opts.account, undefined, "no account: boxLoginTarget decides");
  assert.equal(desk.mounts[0].opts.rememberFor, "claude");
  assert.equal(typeof desk.mounts[0].opts.onSaved, "function");
  desk.mounts[0].host.replaceChildren();
  desk.mounts[0].opts.onCancel();
  assert.ok(labels(desk.mounts[0].host).includes(WORDS.action), "Cancel draws the action again");

  const phone = page({ asPage: false, store: { initialized: true } });
  const pli = phone.acctRow(DEFAULT, null, 0);
  assert.equal(pli.querySelector("p.hint").textContent, WORDS.line, "the phone shows the line");
  assert.equal(buttons(pli).length, 0, "and no button");
});

const TOKEN_DEFAULT = { ...DEFAULT, login_state: "token", token_secret: "ACCT_DEFAULT_TOKEN", token_saved_at: "2026-12-03T09:30:00Z", host_login: "usable" };
const stateTexts = (li) => all(li, ".acct-token-state").map((n) => n.textContent);

test("default with a box token: which login Host and boxes use, then Replace and Remove, on the desktop page and the phone", () => {
  for (const asPage of [true, false]) {
    const box = page({ asPage, store: { initialized: true } });
    const li = box.acctRow(TOKEN_DEFAULT, null, 0);
    assert.deepEqual(li.children.map((c) => c.className), ["acct-head", "acct-meters", "acct-token", "acct-actions"]);
    assert.deepEqual(stateTexts(li), ["Host: your Claude login", "Boxes: token, saved 3 Dec"]);
    const line = li.children[2];
    assert.deepEqual(labels(line), ["Replace", "Remove"]);
    assert.deepEqual(buttons(line).map((b) => b.className), ["btn", "btn dgr"]);
    assert.equal(li.querySelector("p.hint"), null, "no 'Boxes cannot use this login'");
    assert.equal(li.querySelector(".acct-meta").textContent, "claude · /h/.claude", "no bare 'token' beside the Host line");
    buttons(line)[0].click();
    assert.equal(box.mounts[0].host, line);
    assert.equal(box.mounts[0].opts.account, "default");
    assert.equal(box.mounts[0].opts.rememberFor, undefined, "a replaced token changes no New session pick");
    line.replaceChildren();
    box.mounts[0].opts.onCancel();
    assert.deepEqual(labels(line), ["Replace", "Remove"]);
  }
});

test("default's Host part says the login has ended only for the answer \"ended\"", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const host = (patch) => stateTexts(box.acctRow({ ...TOKEN_DEFAULT, ...patch }, null, 0))[0];
  assert.equal(host({ host_login: "ended" }), "Host: box token (your login has ended)");
  assert.equal(host({ host_login: "ended", login_state: "token_locked" }), "Host: box token, once the store is unlocked (your login has ended)");
  for (const host_login of ["usable", "unknown", undefined, ""]) assert.equal(host({ host_login }), "Host: your Claude login", String(host_login));
  // A token that cannot be read stands in for nothing.
  for (const login_state of ["token_missing", "token_unavailable"]) assert.equal(host({ host_login: "ended", login_state }), "Host: your Claude login", login_state);
});

test("default's Host part: a login that was refused and set aside says so, and one button takes it back", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const row = (patch) => box.acctRow({ ...TOKEN_DEFAULT, ...patch }, null, 0);
  assert.equal(stateTexts(row({ host_login: "aside" }))[0], "Host: box token (your login was refused)");
  assert.equal(stateTexts(row({ host_login: "aside", login_state: "token_locked" }))[0], "Host: box token, once the store is unlocked (your login was refused)");
  assert.equal(stateTexts(row({ host_login: "aside", login_state: "token_missing" }))[0], "Host: your Claude login");
  // The person's settings keep the token from every Host session: it is not said to be used there.
  assert.equal(stateTexts(row({ host_login: "elsewhere", host_login_set_aside: true }))[0], "Host: your Claude login");
  const line = (patch) => labels(row(patch).children[2]);
  assert.deepEqual(line({ host_login: "aside" }), ["Use my login again", "Replace", "Remove"]);
  const host = row({ host_login: "aside" }).children[2].children[0];
  assert.deepEqual([host.className, stateTexts(host), labels(host)], ["acct-host", ["Host: box token (your login was refused)"], ["Use my login again"]], "beside the words it is about, not those about boxes");
  for (const host_login of ["usable", "ended", "unknown", undefined]) assert.deepEqual(line({ host_login }), ["Replace", "Remove"], String(host_login));
  assert.deepEqual(line({ host_login: "aside", login_state: "token_missing" }), ["Replace", "Remove"], "the login is what Host uses already");
});

test("default's Host part: a login set aside only in projects that have another one is said, and can be taken back", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const row = (patch) => box.acctRow({ ...TOKEN_DEFAULT, host_login_set_aside: true, ...patch }, null, 0);
  const line = (patch) => labels(row(patch).children[2]);
  for (const host_login of ["usable", "unknown", undefined]) {
    assert.equal(stateTexts(row({ host_login }))[0], "Host: your Claude login; box token in projects whose login was refused", String(host_login));
    assert.deepEqual(line({ host_login }), ["Use my login again", "Replace", "Remove"], String(host_login));
  }
  // The rows above say it already, or nothing stands in for the login.
  assert.equal(stateTexts(row({ host_login: "aside" }))[0], "Host: box token (your login was refused)");
  assert.deepEqual(line({ host_login: "aside" }), ["Use my login again", "Replace", "Remove"]);
  assert.equal(stateTexts(row({ host_login: "ended" }))[0], "Host: box token (your login has ended)");
  assert.deepEqual(line({ host_login: "ended" }), ["Replace", "Remove"], "a login that has ended works in no project");
  for (const login_state of ["token_missing", "token_unavailable"]) {
    assert.equal(stateTexts(row({ host_login: "usable", login_state }))[0], "Host: your Claude login", login_state);
    assert.deepEqual(line({ host_login: "usable", login_state }), ["Replace", "Remove"], login_state);
  }
});

test("default's Boxes part: the day saved, and what is wrong with the token", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const boxes = (patch) => stateTexts(box.acctRow({ ...TOKEN_DEFAULT, ...patch }, null, 0))[1];
  assert.equal(boxes({ token_saved_at: "2027-01-31T23:59:00+07:00" }), "Boxes: token, saved 31 Jan");
  for (const token_saved_at of [undefined, "", "0001-01-01T00:00:00Z"]) assert.equal(boxes({ token_saved_at }), "Boxes: token");
  assert.equal(boxes({ login_state: "token_locked" }), "Boxes: token, saved 3 Dec · unlock the store to start sessions");
  assert.equal(boxes({ login_state: "token_unavailable" }), "Boxes: token, saved 3 Dec · the macOS Keychain did not give the store key");
  assert.equal(boxes({ login_state: "token_missing", token_saved_at: undefined }), "Boxes: token not found (ACCT_DEFAULT_TOKEN)");
});

test("default's Remove asks, then sends one DELETE; a refusal is said", async () => {
  for (const secret of ["ACCT_DEFAULT_TOKEN", "ACCT_CLAUDE_BOX_TOKEN"]) {
    const box = page({ asPage: true, store: { initialized: true } });
    const calls = [], asked = [], errs = [];
    let yes = false, fail = null;
    box.askConfirm = async (o) => { asked.push(o); return yes; };
    box.api = async (url, opts) => { calls.push([opts.method, url]); if (fail) throw fail; return null; };
    box.setAcctErr = (m) => { if (m) errs.push(m); };
    box.refreshProfilesQuiet = async () => { box.log.push("refreshProfilesQuiet"); };
    const remove = () => buttons(box.acctRow({ ...TOKEN_DEFAULT, token_secret: secret }, null, 0)).find((b) => b.textContent === "Remove").onclick();
    await remove();
    assert.deepEqual(calls, [], "Cancel sends nothing");
    assert.equal(asked[0].title, "Remove token");
    assert.equal(asked[0].body, 'Remove the token from "default" and delete it from the encrypted store. Running sessions keep working; new sessions under this account need a token or a login.');
    assert.equal(asked[0].danger, true);
    yes = true;
    await remove();
    assert.deepEqual(calls, [["DELETE", "/api/accounts/default/token"]]);
    assert.ok(box.log.includes("loadAccounts") && box.log.includes("refreshProfilesQuiet"));
    assert.equal(box.notes.at(-1), 'Token removed from "default".');
    fail = new Error("store is locked");
    await remove();
    assert.deepEqual(errs, ["Remove failed: store is locked"]);
  }
});

test("a saved token reloads the list and says New session now picks it", async () => {
  assert.equal(A.acctBoxSavedNote("claude-box"), 'Token saved for "claude-box". New session now picks this account for claude.');
  const box = page({ asPage: true, store: { initialized: true } });
  const li = box.acctRow(DEFAULT, null, 0);
  buttons(li).find((b) => b.textContent === WORDS.action).click();
  await box.mounts[0].opts.onSaved("claude-box");
  assert.deepEqual(box.log, ["loadAccounts", "note"], "the list reloads first, then the note");
  assert.deepEqual(box.notes, [A.acctBoxSavedNote("claude-box")]);
});

test("the default row's Replace says the token is saved and nothing about New session", async () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const li = box.acctRow(TOKEN_DEFAULT, null, 0);
  buttons(li).find((b) => b.textContent === "Replace").click();
  await box.mounts[0].opts.onSaved("default");
  assert.deepEqual(box.log, ["loadAccounts", "note"]);
  assert.deepEqual(box.notes, ['Token saved for "default".']);
});

test("the token line's two buttons are one group, so they wrap together (default and named rows, desktop page and phone)", () => {
  const NAMED = { ...WORK, login_state: "token_locked", token_secret: "ACCT_WORK_TOKEN" };
  for (const asPage of [true, false]) {
    for (const [a, want] of [[{ ...TOKEN_DEFAULT, login_state: "token_locked" }, ["Replace", "Remove"]], [NAMED, ["Replace token", "Remove token"]]]) {
      const li = page({ asPage, store: { initialized: true } }).acctRow(a, null, 0);
      const line = li.children.find((c) => c.className === "acct-token");
      const group = line.children[line.children.length - 1];
      assert.deepEqual([group.tag, group.className], ["div", "acct-actions"], a.name);
      assert.deepEqual(labels(group), want);
      assert.equal(line.children.filter((c) => c.tag === "button").length, 0, "no button beside the group");
    }
  }
});

test("phone: the default row's token line has the same 8px above its tick", () => {
  const phone = fs.readFileSync(path.join(__dirname, "..", "static", "phone.css"), "utf8");
  assert.match(phone, /\.acct-row > \.acct-token \+ \.acct-actions \{ margin-top: 8px; \}/);
});

test("desktop page: the token line sits 8px above the actions line it precedes, inside the desktop block only (M3)", () => {
  const desk = fs.readFileSync(path.join(__dirname, "..", "static", "desktop.css"), "utf8");
  const m = /\.acct-row > \.acct-token \+ \.acct-actions\s*\{([^}]*)\}/.exec(desk);
  assert.ok(m, "the rule");
  assert.match(m[1], /margin-top:\s*8px/);
  assert.ok(desk.indexOf(m[0]) > desk.indexOf("@media (min-width: 701px)"), "desktop only: the phone keeps its order (actions, then the token line)");
});

// Library slice 2 Part B (mock B3; Q7, Q8, N4): every account has the tick, the default's included, with the line right under it in one
// block (.acct-tick), on the desktop page and the phone. The default's tick sends PUT /api/accounts/default with {inherit_personal} only.
test("every account row has the tick (Q7) with its line (Q8) under it, the default's too; the default's PUT is its tick alone", async () => {
  assert.equal(A.ACCT_INHERIT_LABEL, "Bring my own CLAUDE.md, settings, agents and commands into boxes");
  assert.equal(A.ACCT_INHERIT_HELP, "Skills, MCP servers and plugins now come from the Library. Add yours with Add from this machine.");
  for (const asPage of [true, false]) {
    const box = page({ asPage, store: { initialized: true } });
    const puts = [];
    box.api = async (url, opts) => { puts.push([url, opts.method, JSON.parse(opts.body)]); return {}; };
    box.setAcctErr = () => {};
    for (const [a, on] of [[{ ...DEFAULT, inherit_personal: true }, true], [DEFAULT, false], [{ ...WORK, inherit_personal: true }, true], [WORK, false]]) {
      const li = box.acctRow(a, null, 0);
      const ticks = all(li, ".acct-tick");
      assert.equal(ticks.length, 1, a.name + ": one tick block");
      const tick = ticks[0];
      assert.equal(tick.parentNode.className, "acct-actions", "the block is in the actions row");
      assert.equal(tick.parentNode.children[0], tick, "the row's first item");
      assert.deepEqual(tick.children.map((c) => c.tag), ["label", "p"], "the tick, then the line right under it");
      const cb = tick.querySelector("input");
      assert.equal(cb.type, "checkbox");
      assert.equal(cb.checked, on, a.name + (on ? " ticked" : " unticked"));
      assert.equal(tick.children[0].textContent, " " + A.ACCT_INHERIT_LABEL);
      assert.equal(tick.children[1].className, "acct-help");
      assert.equal(tick.children[1].textContent, A.ACCT_INHERIT_HELP);
      if (a.default) assert.deepEqual(buttons(tick.parentNode), [], "the default's actions row has the tick alone");
      else assert.ok(labels(tick.parentNode).includes("Delete…"), "a named account keeps Delete beside the tick");
    }
    const li = box.acctRow({ ...DEFAULT, inherit_personal: true }, null, 0);
    const cb = li.querySelector(".acct-tick input");
    cb.checked = false;
    await cb.onchange();
    const w = box.acctRow({ ...WORK, token_secret: "ACCT_WORK_TOKEN" }, null, 0).querySelector(".acct-tick input");
    w.checked = true;
    await w.onchange();
    assert.deepEqual(puts, [
      ["/api/accounts/default", "PUT", { inherit_personal: false }],
      ["/api/accounts/work", "PUT", { token_secret: "ACCT_WORK_TOKEN", inherit_personal: true }],
    ]);
  }
});

test("app.css: the tick block takes the free width beside the buttons and its own line on the phone; the help line is muted and indented", () => {
  const css = fs.readFileSync(path.join(__dirname, "..", "static", "app.css"), "utf8");
  const phone = fs.readFileSync(path.join(__dirname, "..", "static", "phone.css"), "utf8");
  const rule = (sel) => { const m = new RegExp(sel.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "\\s*\\{([^}]*)\\}").exec(css); return m ? m[1] : ""; };
  assert.match(rule(".acct-actions .acct-tick"), /flex:\s*1 1 0/);
  assert.match(rule(".acct-actions .acct-help"), /color:\s*var\(--muted\)/);
  assert.match(rule(".acct-actions .acct-help"), /margin:\s*var\(--sp-1\) 0 0 22px/);
  // The phone rule lives in phone.css's one @media (max-width: 700px) block (loaded after app.css), not in app.css.
  assert.doesNotMatch(css, /@media[^{]*\{\s*\.acct-actions \.acct-tick/);
  const m = /\.acct-actions \.acct-tick \{ flex: 1 1 100%; \}/.exec(phone);
  assert.ok(m && m.index > phone.indexOf("@media (max-width: 700px) {"), "the phone rule is inside phone.css's block");
});

test("#388: a saved token's row reads 'Token saved YYYY-MM-DD' on the desktop page; no date, no change", () => {
  const box = page({ asPage: true, store: { initialized: true } });
  const state = (a) => box.acctRow(a, null, 0).children[2].querySelector(".acct-token-state").textContent;
  assert.equal(state({ ...WORK, login_state: "token", token_secret: "ACCT_WORK_TOKEN", token_saved_at: "2026-12-03T09:30:00+07:00" }), "Token saved 2026-12-03");
  assert.equal(state({ ...WORK, login_state: "token", token_secret: "WORK_TOK" }), "Token saved", "a token from secret_sources has no date");
  assert.equal(state({ ...WORK, login_state: "token_locked", token_secret: "ACCT_WORK_TOKEN", token_saved_at: "2026-12-03T09:30:00Z" }),
    "Token saved 2026-12-03 · unlock the store to start sessions");
});
