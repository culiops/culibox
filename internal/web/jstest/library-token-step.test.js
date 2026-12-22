"use strict";
// Library 1b Task 10: the token step of "Add from somewhere else" (mocks B1, B1b, B2). A check that asks for a token (auth "bearer") draws
// the Token row from the tokens the server lists for the host: one -> a select with it chosen and Add on; several -> a select with
// nothing chosen and Add off; none -> an amber line with a link to Credentials and Add off. The add posts {check, name, token}.
// Against the fake DOM, the page's scripts in one vm context with NO require (the way the browser runs them).
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");
const { iconStubs } = require("./iconpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

const HOST = "mcp.tracker.example.com";
const URL_ = "https://" + HOST + "/mcp";
const BEARER = (tokens) => ({ check: "c9", kind: "mcp", url: URL_, host: HOST, name: "tracker", auth: "bearer", tokens });
const ONE = BEARER([{ name: "tracker", label: "Tracker" }]);
const TWO = BEARER([{ name: "tracker", label: "Tracker" }, { name: "tracker-readonly", label: "" }]);
const NONE = BEARER([]);
const PLAIN = { check: "c2", kind: "mcp", url: "https://mcp.example-kb.com/mcp", host: "mcp.example-kb.com", name: "example-kb" };

const classes = (n) => n.className.split(/\s+/).filter(Boolean);
const ownText = (n) => n.children.filter((c) => c instanceof Text).map((c) => c.textContent).join("");
const tick = () => new Promise((r) => setImmediate(r));
const plain = (v) => JSON.parse(JSON.stringify(v));

function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const byId = {};
  const modal = doc.createElement("dialog");
  modal.id = "ask-modal"; modal.open = false; byId["ask-modal"] = modal;
  const askBody = doc.createElement("div");
  const askExtra = doc.createElement("div"); askExtra.id = "ask-extra"; askBody.appendChild(askExtra); byId["ask-extra"] = askExtra;
  const askInput = doc.createElement("input"); askInput.id = "ask-input"; askBody.appendChild(askInput); byId["ask-input"] = askInput;
  const askOk = doc.createElement("button"); askOk.id = "ask-ok"; byId["ask-ok"] = askOk;
  const addBtn = doc.createElement("button"); addBtn.id = "set-act-library"; byId["set-act-library"] = addBtn;
  doc.getElementById = (id) => byId[id] || null;
  let current = null;
  modal.close = (v) => { if (current) { const c = current; current = null; modal.open = false; c.resolve({ outcome: v === "confirm" ? "confirm" : "cancel", value: askInput.value }); } };
  const box = Object.assign({
    asks: [], pendings: [], opened: [],
    askDialog: (opts) => new Promise((resolve) => {
      askInput.value = opts.input ? (opts.value || "") : ""; askInput.oninput = null; askOk.disabled = false;
      modal.open = true;
      const a = { opts, resolve: (v) => { modal.open = false; resolve(v); }, input: askInput, ok: askOk };
      current = a; box.asks.push(a);
    }),
    withPending: (el, label, fn) => { box.pendings.push({ el, label }); return fn(); },
    openSettings: (tab, group) => box.opened.push([tab, group]),
    document: doc, console, Promise, Number, Array, String, Object, Math, JSON,
    pendingRegion: () => () => {},
  }, iconStubs(() => new Node("svg", doc)), over || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["accessmodel.js", "libraryupdates.js", "librarymodel.js", "libraryfolders.js", "librarytools.js", "librarypage.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  return { box, byId, modal, lex: (name) => vm.runInContext(name, ctx), ctx };
}

// An api that records [path, method, body] and answers like the server.
function libApi(answers) {
  const calls = [];
  const api = async (p, o) => {
    const method = (o && o.method) || "GET";
    calls.push([p, method, o && o.body ? JSON.parse(o.body) : undefined]);
    const a = answers && answers[method + " " + p];
    if (a instanceof Error) throw a;
    if (typeof a === "function") return a(calls);
    if (a !== undefined) return a;
    if (p === "/api/library/add") return { added: [{ kind: "mcp", name: "tracker" }] };
    return { entries: [], host: null };
  };
  return { api, calls };
}
const refusal = (msg, code, status) => Object.assign(new Error(msg), { code, status: status || 422 });
const last = (p) => p.box.asks[p.box.asks.length - 1];
async function asks(p, n) { for (let i = 0; i < 20 && p.box.asks.length < n; i++) await tick(); assert.strictEqual(p.box.asks.length, n); return last(p); }
// The user presses Add: only a button that is not disabled does anything.
function press(ask) {
  assert.strictEqual(ask.ok.disabled, false, "Add is on");
  ask.resolve({ outcome: "confirm", value: ask.input.value });
}
const nodesOf = (ask) => ask.opts.extra;
const kvsOf = (ask) => nodesOf(ask)[1];
const rowLabels = (kvs) => kvs.children.filter((_, i) => i % 2 === 0).map((c) => c.textContent);
// The Token row's value span holds the cell.
const tokenCell = (ask) => { const kvs = kvsOf(ask); return kvs.children[kvs.children.indexOf(kvs.children.find((c) => c.textContent === "Token")) + 1].children[0]; };
const selectOf = (ask) => tokenCell(ask).querySelector("select");
// pick: the user chooses a token in the select.
function pick(ask, v) { const s = selectOf(ask); s.value = v; s.onchange(); }
const typeName = (ask, v) => { ask.input.value = v; ask.input.oninput(); };

// ---------------------------------------------------------------------------------------------------------------------------

test("model: libTokenStep draws one, several and no candidate (C1)", () => {
  const p = page();
  const step = (res) => plain(p.lex("libTokenStep")(res));
  const one = step(ONE);
  assert.deepStrictEqual(one.choices.map((c) => c.name), ["tracker"]);
  assert.strictEqual(one.pick, "tracker");
  assert.strictEqual(one.canAdd, true);
  assert.strictEqual(one.line, "CuliBox sends this token to " + HOST);
  const two = step(TWO);
  assert.deepStrictEqual(two.choices.map((c) => c.name), ["tracker", "tracker-readonly"]);
  assert.strictEqual(two.pick, "");
  assert.strictEqual(two.canAdd, false);
  assert.strictEqual(two.line, "CuliBox sends this token to " + HOST);
  const none = step(NONE);
  assert.deepStrictEqual(none.choices, []);
  assert.strictEqual(none.pick, "");
  assert.strictEqual(none.canAdd, false);
  assert.strictEqual(none.line, "Add a token for " + HOST + " in Credentials");
  assert.deepStrictEqual(step(Object.assign({}, ONE, { tokens: undefined })).choices, [], "no list is no candidate");
  assert.deepStrictEqual(step(BEARER([null, { name: "" }, { label: "x" }, { name: "a" }])).choices.map((c) => c.name), ["a"], "unusable entries are dropped");
  assert.strictEqual(one.rows[0].label, "Kind");
  assert.strictEqual(one.rows[0].value, "MCP server");
  assert.ok(!one.rows.some((r) => r.label === "Websites"), "no Websites row for a bearer entry");
});

test("model: the words are the plan's, with the host filled in", () => {
  const p = page();
  assert.strictEqual(p.lex("LIB_SENDS_TOKEN")("h.example.com"), "CuliBox sends this token to h.example.com");
  assert.strictEqual(p.lex("LIB_ADD_TOKEN_FOR")("h.example.com"), "Add a token for h.example.com in Credentials");
  assert.strictEqual(p.lex("LIB_ASKS_TOKEN"), "This server asks for a token.");
  assert.strictEqual(p.lex("LIB_TOKEN_STAYS"), "The token stays on this computer. The box does not get it.");
});

test("B1: one candidate draws the select with that token chosen, the host line and the muted line; Add is on; no Websites row", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(ONE);
  const ask = await asks(p, 1);
  const kvs = kvsOf(ask);
  assert.deepStrictEqual(rowLabels(kvs), ["Kind", "Token"]);
  assert.strictEqual(ownText(kvs.children[1]), "MCP server");
  const cell = tokenCell(ask);
  assert.deepStrictEqual(classes(cell), ["lib-tokcell"]);
  assert.strictEqual(cell.children[0].textContent, "This server asks for a token.");
  const sel = selectOf(ask);
  assert.strictEqual(sel.tag, "select");
  assert.deepStrictEqual(classes(sel), ["pfv-ctl", "pfv-select", "fld"]);
  assert.strictEqual(sel.getAttribute("aria-label"), "Token");
  assert.deepStrictEqual(sel.children.map((o) => [o.value, o.textContent]), [["", ""], ["tracker", "tracker"]]);
  assert.strictEqual(sel.value, "tracker");
  const after = cell.children.slice(cell.children.indexOf(sel) + 1);
  assert.deepStrictEqual(after.map((c) => c.textContent), ["CuliBox sends this token to " + HOST, "The token stays on this computer. The box does not get it."]);
  assert.ok(classes(after[1]).includes("lib-muted"));
  assert.strictEqual(ask.ok.disabled, false);
  assert.strictEqual(ask.opts.input, true);
  assert.strictEqual(ask.opts.value, "tracker");
  ask.resolve({ outcome: "cancel", value: "" });
  assert.strictEqual(await flow, "cancel");
});

test("B1b: several candidates open with nothing chosen and Add off until one is chosen", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(TWO);
  const ask = await asks(p, 1);
  const sel = selectOf(ask);
  assert.deepStrictEqual(sel.children.map((o) => o.value), ["", "tracker", "tracker-readonly"]);
  assert.strictEqual(sel.value, "");
  assert.strictEqual(ask.ok.disabled, true, "nothing chosen");
  pick(ask, "tracker-readonly");
  assert.strictEqual(ask.ok.disabled, false, "a token is chosen");
  pick(ask, "");
  assert.strictEqual(ask.ok.disabled, true, "chosen back to nothing");
  pick(ask, "tracker");
  ask.resolve({ outcome: "cancel", value: "" });
  await flow;
});

test("C2: one gate for Add: the name and the token both have to be there, in either order, and typing never undoes the token's part", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(TWO);
  const ask = await asks(p, 1);
  assert.strictEqual(ask.ok.disabled, true);
  typeName(ask, "  ");
  assert.strictEqual(ask.ok.disabled, true, "no name, no token");
  pick(ask, "tracker");
  assert.strictEqual(ask.ok.disabled, true, "a token but no name");
  typeName(ask, "tracker");
  assert.strictEqual(ask.ok.disabled, false, "both");
  typeName(ask, "tracker2");
  assert.strictEqual(ask.ok.disabled, false, "typing keeps the token's part");
  typeName(ask, "");
  assert.strictEqual(ask.ok.disabled, true);
  pick(ask, "tracker-readonly");
  assert.strictEqual(ask.ok.disabled, true, "choosing a token does not undo the empty name");
  typeName(ask, "x");
  assert.strictEqual(ask.ok.disabled, false);
  ask.resolve({ outcome: "cancel", value: "" });
  await flow;
});

test("B2: no candidate says so in amber with a Credentials link; Add stays off whatever the name", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(NONE);
  const ask = await asks(p, 1);
  assert.deepStrictEqual(rowLabels(kvsOf(ask)), ["Kind", "Token"]);
  const cell = tokenCell(ask);
  assert.strictEqual(cell.children[0].textContent, "This server asks for a token.");
  assert.strictEqual(selectOf(ask), null, "no select");
  const warn = cell.children[1];
  assert.ok(classes(warn).includes("lib-warn"));
  assert.strictEqual(ownText(warn), "Add a token for " + HOST + " in ");
  const link = warn.querySelector("button.link");
  assert.strictEqual(link.textContent, "Credentials");
  assert.strictEqual(link.type, "button");
  assert.strictEqual(cell.children.length, 2, "no host line and no muted line without a token");
  assert.strictEqual(ask.ok.disabled, true);
  typeName(ask, "anything");
  assert.strictEqual(ask.ok.disabled, true, "typing a name cannot turn Add on");
  link.click();
  assert.strictEqual(p.modal.open, false, "the dialog closes");
  assert.deepStrictEqual(plain(p.box.opened), [["creds", "tokens"]], "Credentials > Tokens opens");
  assert.strictEqual(await flow, "cancel");
});

test("Add posts {check, name, token} and shows the page's Checking… state while the server verifies the token", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const L = libApi({ "POST /api/library/add": async () => { await gate; return { added: [{ kind: "mcp", name: "tracker" }] }; } });
  const p = page({ api: L.api });
  const flow = p.lex("libpMcpStep")(TWO);
  const ask = await asks(p, 1);
  pick(ask, "tracker-readonly");
  typeName(ask, "  tracker  ");
  press(ask);
  for (let i = 0; i < 5; i++) await tick();
  assert.deepStrictEqual(L.calls, [["/api/library/add", "POST", { check: "c9", name: "tracker", token: "tracker-readonly" }]]);
  assert.deepStrictEqual(p.box.pendings.map((x) => [x.el === p.byId["set-act-library"], x.label]), [[true, "Checking…"]]);
  release();
  assert.strictEqual(await flow, "added");
});

test("a one-candidate add sends that token without the user touching the select", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpMcpStep")(ONE);
  press(await asks(p, 1));
  assert.strictEqual(await flow, "added");
  assert.deepStrictEqual(L.calls, [["/api/library/add", "POST", { check: "c9", name: "tracker", token: "tracker" }]]);
});

test("a refusal of the token keeps step 2 open with the server's words under the Token row, the name and the choice kept", async () => {
  for (const [code, status, words] of [
    ["token_refused", 422, mcpWords("did not accept")],
    ["token_check_failed", 422, "CuliBox could not check this token with " + HOST + ". Try again."],
    ["store_locked", 423, "the credential store is locked; unlock it and try again"],
    ["busy", 429, "CuliBox is already checking other addresses. Try again in a minute."],
  ]) {
    const L = libApi({ "POST /api/library/add": refusal(words, code, status) });
    const p = page({ api: L.api });
    const flow = p.lex("libpMcpStep")(TWO);
    const ask = await asks(p, 1);
    pick(ask, "tracker-readonly");
    typeName(ask, "mine");
    press(ask);
    const again = await asks(p, 2);
    const cell = tokenCell(again);
    const err = cell.children[cell.children.length - 1];
    assert.strictEqual(err.textContent, words, code);
    assert.ok(classes(err).includes("lib-help") && classes(err).includes("err"), code + ": the error tone");
    assert.strictEqual(selectOf(again).value, "tracker-readonly", code + ": the choice is kept");
    assert.strictEqual(again.opts.value, "mine", code + ": the name is kept");
    assert.strictEqual(again.ok.disabled, false, code + ": Add is on again (a token is chosen)");
    assert.ok(!again.opts.extra.some((n) => n !== kvsOf(again) && n.className === "lib-help err"), code + ": no second error line outside the Token row");
    again.resolve({ outcome: "cancel", value: "" });
    assert.strictEqual(await flow, "cancel", code);
  }
  function mcpWords(w) { return HOST + " " + w + " this token."; }
});

test("token_choice goes back to step 1 with the address kept and the server's words", async () => {
  const words = "That token cannot be sent to " + HOST + " any more. Check the address again.";
  const L = libApi({ "POST /api/library/check": ONE, "POST /api/library/add": refusal(words, "token_choice", 422) });
  const p = page({ api: L.api });
  const flow = p.lex("libpAddStart")();
  const s1 = await asks(p, 1);
  s1.resolve({ outcome: "confirm", value: URL_ });
  press(await asks(p, 2));
  const again = await asks(p, 3);
  assert.strictEqual(again.opts.title, "Add from somewhere else", "step 1");
  assert.strictEqual(again.opts.value, URL_, "the address is kept");
  const kids = again.input.parent.children;
  const help = kids[kids.indexOf(again.input) + 1];
  assert.strictEqual(help.className, "lib-help err");
  assert.strictEqual(help.textContent, words);
  again.resolve({ outcome: "cancel", value: "" });
  await flow;
});

test("a refused add of another kind (a name refusal, auth_form) keeps its 1a behaviour for a token step too", async () => {
  const L = libApi({ "POST /api/library/add": refusal("That name is taken.", "name_taken", 409) });
  const p = page({ api: L.api });
  const flow = p.lex("libpMcpStep")(ONE);
  press(await asks(p, 1));
  const again = await asks(p, 2);
  assert.strictEqual(again.opts.extra[2].textContent, "That name is taken.", "the name refusal sits under the grid as in 1a");
  assert.strictEqual(again.opts.extra[2].className, "lib-help err");
  assert.strictEqual(selectOf(again).value, "tracker");
  again.resolve({ outcome: "cancel", value: "" });
  await flow;
  const L2 = libApi({ "POST /api/library/add": refusal("The server asked for something else.", "auth_form", 422) });
  const p2 = page({ api: L2.api });
  const flow2 = p2.lex("libpMcpStep")(ONE);
  press(await asks(p2, 1));
  const out = await flow2;
  assert.deepStrictEqual(plain(out), { again: "The server asked for something else." }, "any other refusal returns to step 1 as before");
});

test("a 1a MCP check (no auth) is unchanged: Websites row, Token none needed, body {check, name}, no pending on the add", async () => {
  const L = libApi();
  const p = page({ api: L.api });
  const flow = p.lex("libpMcpStep")(PLAIN);
  const ask = await asks(p, 1);
  const kvs = kvsOf(ask);
  assert.deepStrictEqual(rowLabels(kvs), ["Kind", "Websites", "Token"]);
  assert.deepStrictEqual(kvs.children.filter((_, i) => i % 2 === 1).map((c) => c.textContent), ["MCP server", "mcp.example-kb.com", "none needed"]);
  assert.strictEqual(ask.ok.disabled, false);
  press(ask);
  assert.strictEqual(await flow, "added");
  assert.deepStrictEqual(L.calls, [["/api/library/add", "POST", { check: "c2", name: "example-kb" }]]);
  assert.deepStrictEqual(p.box.pendings, []);
});

test("the token step opens nothing and touches nothing when another dialog is already open", async () => {
  const p = page({ api: libApi().api });
  const other = p.byId["ask-input"];
  const marker = () => {};
  other.oninput = marker;
  p.byId["ask-ok"].disabled = false;
  p.modal.open = true;
  p.box.askDialog = (opts) => { p.box.asks.push({ opts }); return Promise.resolve({ outcome: "cancel", value: "" }); };
  assert.strictEqual(await p.lex("libpMcpStep")(TWO), "cancel");
  assert.strictEqual(p.box.asks.length, 0);
  assert.strictEqual(other.oninput, marker);
  assert.strictEqual(p.byId["ask-ok"].disabled, false);
});

test("Add says why it is off: the visible Add-a-token sentence is its title in the none case, and the title goes when the dialog is done", async () => {
  const p = page({ api: libApi().api });
  const flow = p.lex("libpMcpStep")(NONE);
  const ask = await asks(p, 1);
  assert.strictEqual(ask.ok.disabled, true);
  assert.strictEqual(ask.ok.title, "Add a token for " + HOST + " in Credentials");
  ask.resolve({ outcome: "cancel", value: "" });
  await flow;
  assert.ok(!ask.ok.title, "the next dialog's Add does not inherit the reason");
});

test("with several tokens and none chosen Add has no reason title (no existing words fit); a one-token step has none either", async () => {
  for (const res of [TWO, ONE]) {
    const p = page({ api: libApi().api });
    const flow = p.lex("libpMcpStep")(res);
    const ask = await asks(p, 1);
    assert.ok(!ask.ok.title, "no title");
    ask.resolve({ outcome: "cancel", value: "" });
    await flow;
  }
});

test("a refusal line under the Token row goes when another token is chosen", async () => {
  const L = libApi({ "POST /api/library/add": refusal(HOST + " did not accept this token.", "token_refused", 422) });
  const p = page({ api: L.api });
  const flow = p.lex("libpMcpStep")(TWO);
  const ask = await asks(p, 1);
  pick(ask, "tracker");
  press(ask);
  const again = await asks(p, 2);
  const cell = tokenCell(again);
  assert.strictEqual(cell.children.filter((c) => classes(c).includes("err")).length, 1, "the refusal is shown");
  pick(again, "tracker-readonly");
  assert.strictEqual(cell.children.filter((c) => classes(c).includes("err")).length, 0, "choosing another token clears it");
  assert.strictEqual(again.ok.disabled, false);
  again.resolve({ outcome: "cancel", value: "" });
  await flow;
});

test("desktop.css: the token cell stacks its lines and the select has the editor's size, scoped to #ask-modal", () => {
  const css = read("desktop.css");
  const rule = (sel) => { const m = css.match(new RegExp("^\\s*" + sel.replace(/[.*+?^${}()|[\]\\#]/g, "\\$&") + "\\s*\\{([^}]*)\\}", "m")); return m ? m[1] : ""; };
  assert.match(rule("#ask-modal .lib-tokcell"), /display:\s*grid/);
  assert.match(rule("#ask-modal .lib-tokcell .lib-muted"), /color:\s*var\(--muted\)/);
  assert.match(rule("#ask-modal .lib-tokcell .pfv-ctl"), /min-width:\s*180px/);
  assert.match(rule("#ask-modal .lib-tokcell .pfv-ctl"), /height:\s*28px/);
  assert.match(css, /#ask-modal \.lib-tokcell \.pfv-select\s*\{[^}]*appearance:\s*none/, "the editor's select skin is cloned for the dialog");
  assert.match(css, /#ask-modal \.lib-tokcell \.pfv-ctl:focus-visible/);
});
