"use strict";
// boxlogin.js, the DOM half (#384): the shared "paste a setup-token for boxes" component and boxLoginNow, against the shared fake DOM
// (the repo has no jsdom). The real boxlogin.js runs in a vm; the page globals it leans on (api, the store, the account list, the
// dialogs) are stubs that record what they were asked. acctTokenId, acctPutBody and the spawn-choices functions are the page's own.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text, EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const accountsJs = require("../static/accounts.js");
const spawnformJs = require("../static/spawnform.js");
const SRC = fs.readFileSync(path.join(STATIC, "boxlogin.js"), "utf8");

const ID = "ACCT_CLAUDE_BOX_TOKEN";
const DEFAULT = { name: "default", default: true, login_state: "logged_in" };

// One page. `script` maps "METHOD path" to a result or a function (a thrown value rejects); an unlisted call answers null.
function page(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new EvNode(t, doc); // EvNode: the component's root takes a keydown listener
  doc.createTextNode = (t) => new Text(t);
  const ls = {};
  const box = {
    document: doc, console, Date, JSON, Promise, Array, Object,
    calls: [], log: [], saved: [], asked: [], script: {}, answers: [],
    storeState: { initialized: true }, credView: null, accountsCache: [DEFAULT],
    localStorage: { getItem: (k) => (k in ls ? ls[k] : null), setItem: (k, v) => { ls[k] = String(v); } },
    ls,
    acctTokenId: accountsJs.acctTokenId, acctPutBody: accountsJs.acctPutBody,
    spawnChoicesRead: spawnformJs.spawnChoicesRead, spawnChoicesRecord: spawnformJs.spawnChoicesRecord, spawnCarryPlan: spawnformJs.spawnCarryPlan,
    SPAWN_CHOICES_KEY: spawnformJs.SPAWN_CHOICES_KEY,
    api: async (p, o) => {
      const method = (o && o.method) || "GET";
      const body = o && o.body ? JSON.parse(o.body) : undefined;
      box.calls.push([method, p, body]);
      const r = box.script[method + " " + p];
      if (typeof r === "function") return r(body);
      if (r instanceof Error) throw r;
      return r === undefined ? null : r;
    },
    // The page's credRefreshView re-reads GET /api/store into storeState; `server` is what that read answers.
    credRefreshView: async () => {
      box.log.push("credRefreshView");
      if (box.refreshOK === false) return false;
      if (box.server) box.storeState = box.server;
      return true;
    },
    credStoreCreateNode: (onDone, hold, lead, secondary) => {
      box.log.push("credStoreCreateNode");
      box.storeArgs = { hold, lead, secondary };
      box.storeDone = onDone;
      const n = doc.createElement("div");
      n.className = "storecreate";
      n.textContent = "Create the encrypted store";
      return n;
    },
    fetchAccounts: async () => { box.log.push("fetchAccounts"); return true; },
    refreshStore: async () => { box.log.push("refreshStore"); },
    askPrompt: async (o) => { box.asked.push(o); return box.answers.length ? box.answers.shift() : null; },
  };
  Object.assign(box, over || {});
  vm.createContext(box);
  // The pure half pulls spawnform.js / accounts.js through require when a name is not a page global; the page has them as globals.
  new vm.Script(SRC, { filename: "boxlogin.js" }).runInContext(box);
  return box;
}

const tick = () => new Promise((r) => setImmediate(r));
const all = (host, sel) => Array.from(host.querySelectorAll(sel));
const field = (host) => all(host, "input")[0];
const button = (host, label) => all(host, "button").find((b) => b.textContent === label);
const alertText = (host) => (all(host, "div").find((d) => d.getAttribute("role") === "alert") || { textContent: "<none>" }).textContent;
const writes = (box) => box.calls.filter((c) => c[0] !== "GET");
const accountCalls = (box) => box.calls.filter((c) => c[1].startsWith("/api/accounts"));

async function mounted(box, opts) {
  const host = box.document.createElement("div");
  host.appendChild(box.document.createElement("span")); // an old child: mount replaces the host's children
  await box.boxLoginMount(host, opts);
  return host;
}
async function paste(box, host, value) {
  field(host).value = value;
  await button(host, "Save token").onclick();
}

test("no store: the store view is read first, then the store form; once made, only the paste field (no stale store line)", async () => {
  // storeState is the page's old value; only the stubbed refresh (the real credRefreshView re-reads /api/store) may flip it.
  const box = page({ storeState: { initialized: false }, server: { initialized: false } });
  const host = await mounted(box, {});
  assert.deepStrictEqual(box.log, ["credRefreshView", "credStoreCreateNode"]);
  assert.strictEqual(box.storeArgs.secondary, true);
  assert.strictEqual(box.storeArgs.hold, false);
  assert.ok(box.storeArgs.lead.includes("encrypted store"));
  assert.ok(host.textContent.includes("Create the encrypted store"));
  assert.strictEqual(all(host, "input").length, 0, "no paste field before the store exists");

  box.server = { initialized: true }; // the store is made on the server; the page learns it only by re-reading
  assert.strictEqual(box.storeState.initialized, false);
  await box.storeDone();
  assert.ok(!host.textContent.includes("Create the encrypted store"), "the store line does not survive the store");
  assert.ok(all(host, "input").some((i) => i.type === "password"));
  assert.strictEqual(alertText(host), "");
  assert.strictEqual(box.log.filter((l) => l === "credStoreCreateNode").length, 1, "the store form is not drawn a second time");
});

test("no store, onCancel set: a Cancel button next to the store form, inside the guarded root, calls onCancel; none without onCancel (M5)", async () => {
  const box = page({ storeState: { initialized: false }, server: { initialized: false } });
  let cancels = 0;
  const host = await mounted(box, { onCancel: () => { cancels++; } });
  const root = all(host, "div").find((d) => d.className === "boxlogin");
  assert.ok(root, "the guarded .boxlogin root");
  const cancel = button(host, "Cancel");
  assert.ok(cancel, "a Cancel button");
  assert.strictEqual(cancel.type, "button");
  assert.strictEqual(cancel.className, "btn");
  assert.ok(root.children.includes(cancel), "inside the root, so Enter handling and the styles reach it");
  assert.ok(root.textContent.includes("Create the encrypted store"), "next to the store form");
  assert.strictEqual(cancels, 0);
  cancel.onclick();
  assert.strictEqual(cancels, 1);
  const plain = page({ storeState: { initialized: false }, server: { initialized: false } });
  const bare = await mounted(plain, {});
  assert.strictEqual(button(bare, "Cancel"), undefined, "no onCancel: no Cancel");
});

test("no store and the store details cannot be read: an error line, not a store form that could ask the wrong thing", async () => {
  const box = page({ storeState: { initialized: false }, refreshOK: false });
  const host = await mounted(box, {});
  assert.ok(!box.log.includes("credStoreCreateNode"));
  assert.ok(!host.textContent.includes("Create the encrypted store"));
  assert.strictEqual(alertText(host), "Could not read the encrypted store's details. Close this and try again.");
  assert.strictEqual(all(host, "input").length, 0);
});

test("claude-box is made with its token: the value, then the account naming it; no profile is written", async () => {
  const box = page();
  const host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "tok-1");
  assert.deepStrictEqual(writes(box), [
    ["PUT", "/api/store/values/" + ID, { value: "tok-1" }],
    ["POST", "/api/accounts", { name: "claude-box", provider: "claude", token_secret: ID }],
  ]);
  assert.ok(!box.calls.some((c) => c[1].startsWith("/api/profiles")), "no profile is written");
  assert.strictEqual(field(host).value, "");
  assert.ok(box.log.includes("fetchAccounts") && box.log.includes("refreshStore"));
  assert.deepStrictEqual(box.saved, ["claude-box"]);
  assert.deepStrictEqual(box.ls, {}, "nothing remembered without rememberFor");
});

test("an existing claude-box: reused when shaped, linked when it has no token, asked a new name otherwise", async () => {
  const cb = { name: "claude-box", provider: "claude" };

  let box = page({ accountsCache: [DEFAULT, { ...cb, token_secret: ID }] });
  let host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "tok-2");
  assert.deepStrictEqual(writes(box), [["PUT", "/api/store/values/" + ID, { value: "tok-2" }]]);
  assert.deepStrictEqual(accountCalls(box).filter((c) => c[0] !== "GET"), []);
  assert.deepStrictEqual(box.saved, ["claude-box"]);

  box = page({ accountsCache: [DEFAULT, { ...cb, token_secret: "" }] });
  host = await mounted(box, {});
  await paste(box, host, "tok-3");
  assert.deepStrictEqual(writes(box), [
    ["PUT", "/api/store/values/" + ID, { value: "tok-3" }],
    ["PUT", "/api/accounts/claude-box", { token_secret: ID, inherit_personal: false }],
  ]);

  const personal = { ...cb, inherit_personal: true, token_secret: "" };
  box = page({ accountsCache: [DEFAULT, personal] });
  box.answers.push("box-2");
  host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "tok-4");
  assert.strictEqual(box.asked.length, 1);
  assert.deepStrictEqual(
    { title: box.asked[0].title, label: box.asked[0].label, placeholder: box.asked[0].placeholder, confirmLabel: box.asked[0].confirmLabel },
    { title: "Name the token account", label: "Name", placeholder: "claude-box-2", confirmLabel: "Create" });
  assert.ok(box.asked[0].body.includes("An account named claude-box already exists"));
  assert.deepStrictEqual(writes(box), [
    ["PUT", "/api/store/values/ACCT_BOX_2_TOKEN", { value: "tok-4" }],
    ["POST", "/api/accounts", { name: "box-2", provider: "claude", token_secret: "ACCT_BOX_2_TOKEN" }],
  ]);
  assert.deepStrictEqual(box.saved, ["box-2"]);

  box = page({ accountsCache: [DEFAULT, personal] });
  box.answers.push(null);
  host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "tok-5");
  assert.deepStrictEqual(writes(box), [], "a dismissed name sends nothing");
  assert.strictEqual(field(host).value, "");
  assert.deepStrictEqual(box.saved, []);

  // An account this flow made earlier under another name is reused by that name, linked when it has no token.
  for (const [ts, expectWrites] of [
    ["ACCT_BOX_2_TOKEN", [["PUT", "/api/store/values/ACCT_BOX_2_TOKEN", { value: "tok-7" }]]],
    ["", [["PUT", "/api/store/values/ACCT_BOX_2_TOKEN", { value: "tok-7" }], ["PUT", "/api/accounts/box-2", { token_secret: "ACCT_BOX_2_TOKEN", inherit_personal: false }]]],
  ]) {
    box = page({ accountsCache: [DEFAULT, personal, { name: "box-2", provider: "claude", token_secret: ts }] });
    box.answers.push("box-2");
    host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
    await paste(box, host, "tok-7");
    assert.deepStrictEqual(writes(box), expectWrites, "reused box-2 with token_secret " + JSON.stringify(ts));
    assert.deepStrictEqual(box.saved, ["box-2"]);
    assert.strictEqual(alertText(host), "");
  }
  // But one set up another way (a token under a different id, or the personal login) is still refused.
  for (const other of [{ token_secret: "MY_TOKEN" }, { inherit_personal: true }]) {
    box = page({ accountsCache: [DEFAULT, personal, { name: "box-2", provider: "claude", ...other }] });
    box.answers.push("box-2");
    host = await mounted(box, {});
    await paste(box, host, "tok-8");
    assert.deepStrictEqual(writes(box), [], "box-2 set up another way");
    assert.ok(alertText(host).includes("set up another way"));
  }

  // A name that would land on another account's token, or that the server would refuse, sends nothing either.
  for (const bad of ["claude-box", "default", "Work Box", ""]) {
    box = page({ accountsCache: [DEFAULT, personal] });
    box.answers.push(bad);
    host = await mounted(box, {});
    await paste(box, host, "tok-6");
    assert.deepStrictEqual(writes(box), [], "refused name " + JSON.stringify(bad));
    assert.notStrictEqual(alertText(host), "");
    assert.strictEqual(field(host).value, "");
  }
});

test("opts.account puts the token on that account", async () => {
  const box = page({ accountsCache: [DEFAULT, { name: "work", provider: "claude", login_state: "logged_in" }] });
  const host = await mounted(box, { account: "work", onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "tok-7");
  assert.deepStrictEqual(writes(box), [
    ["PUT", "/api/store/values/ACCT_WORK_TOKEN", { value: "tok-7" }],
    ["PUT", "/api/accounts/work", { token_secret: "ACCT_WORK_TOKEN", inherit_personal: false }],
  ]);
  assert.deepStrictEqual(box.saved, ["work"]);
});

test("rememberFor writes the remembered account and keeps the profile's other choices; without it nothing is written", async () => {
  const key = spawnformJs.SPAWN_CHOICES_KEY;
  const before = JSON.stringify({ v: 1, profiles: { claude: { t: 1, options: { model: "opus" }, account: "" } } });
  let box = page();
  box.ls[key] = before;
  let host = await mounted(box, { rememberFor: "claude" });
  await paste(box, host, "tok-8");
  const got = JSON.parse(box.ls[key]);
  assert.strictEqual(got.profiles.claude.account, "claude-box");
  assert.deepStrictEqual(got.profiles.claude.options, { model: "opus" });

  box = page();
  box.ls[key] = before;
  host = await mounted(box, {});
  await paste(box, host, "tok-9");
  assert.strictEqual(box.ls[key], before);
});

test("an empty paste sends nothing; a refused save shows the server's words as text and keeps the form", async () => {
  const box = page();
  const host = await mounted(box, { onSaved: (n) => box.saved.push(n) });
  await paste(box, host, "");
  assert.strictEqual(alertText(host), "Paste the token first.");
  assert.deepStrictEqual(box.calls.filter((c) => c[0] !== "GET"), []);

  box.script["PUT /api/store/values/" + ID] = Object.assign(new Error("store is locked"), { code: "locked", status: 423 });
  await paste(box, host, "<b>tok</b>");
  assert.strictEqual(alertText(host), "Saving the token failed: store is locked");
  assert.deepStrictEqual(box.saved, []);
  assert.strictEqual(field(host).value, "");
  assert.ok(button(host, "Save token") && !button(host, "Save token").disabled, "the form stays, usable again");
  assert.deepStrictEqual(writes(box).map((c) => c[0] + " " + c[1]), ["PUT /api/store/values/" + ID]);

  // The value is stored but the account step is refused: said so, the field still empty.
  box.script["PUT /api/store/values/" + ID] = null;
  box.script["POST /api/accounts"] = Object.assign(new Error("name taken"), { status: 409 });
  await paste(box, host, "tok-10");
  assert.strictEqual(alertText(host), "The token is stored, but the account could not be created: name taken");
  assert.strictEqual(field(host).value, "");
  assert.deepStrictEqual(box.saved, []);
});

test("the form: a password field set like the account row's, the help line with its <code>, Save, Cancel only when asked", async () => {
  const box = page();
  let host = await mounted(box, {});
  const f = field(host);
  assert.strictEqual(f.type, "password");
  assert.strictEqual(f.autocomplete, "new-password");
  assert.strictEqual(f.getAttribute("autocorrect"), "off");
  assert.strictEqual(f.spellcheck, false);
  assert.strictEqual(f.placeholder, "Paste a setup-token");
  const code = all(host, "code");
  assert.strictEqual(code.length, 1);
  assert.strictEqual(code[0].textContent, "claude setup-token");
  assert.ok(host.textContent.includes("On a machine with no browser, run it on your laptop and paste the result here."));
  assert.ok(!host.textContent.includes("`"));
  assert.ok(button(host, "Save token"));
  assert.strictEqual(button(host, "Cancel"), undefined);

  let cancelled = 0;
  host = await mounted(box, { onCancel: () => { cancelled++; } });
  button(host, "Cancel").click();
  assert.strictEqual(cancelled, 1);

  // Enter in the field clicks Save.
  const f2 = field(host);
  f2.value = "tok-11";
  let prevented = false;
  f2.onkeydown({ key: "Enter", preventDefault() { prevented = true; } });
  await tick();
  await tick();
  assert.ok(prevented);
  assert.strictEqual(writes(box)[0][1], "/api/store/values/" + ID);
});

test("boxLoginNow reads the stored choice and the account list", () => {
  const key = spawnformJs.SPAWN_CHOICES_KEY;
  const claude = { name: "claude", claude: true, box_claude_credential: "no" };
  const box = page({ accountsCache: [DEFAULT, { name: "claude-box", provider: "claude", token_secret: ID, login_state: "token" }] });
  box.ls[key] = JSON.stringify({ v: 1, profiles: { claude: { t: 1, options: {}, account: "claude-box" } } });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(box.boxLoginNow(claude))), { account: "claude-box", state: "token" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(box.boxLoginNow(null))), { account: "", state: "" });
  // Storage that throws: the profile's own account, not a crash.
  box.localStorage = { getItem() { throw new Error("denied"); } };
  assert.deepStrictEqual(JSON.parse(JSON.stringify(box.boxLoginNow(claude))), { account: "default", state: "none" });
});

test("everything the component draws sits in one .boxlogin root: the store form, its read error and the paste form (the styles are scoped to it)", async () => {
  for (const [over, probe] of [
    [{ storeState: { initialized: false }, server: { initialized: false } }, ".storecreate"],
    [{ storeState: { initialized: false }, refreshOK: false }, ".ent-err"],
    [{}, "input"],
  ]) {
    const box = page(over);
    const host = await mounted(box, {});
    assert.strictEqual(host.children.length, 1, probe);
    assert.strictEqual(host.children[0].className, "boxlogin", probe);
    assert.ok(all(host.children[0], probe).length >= 1, probe + " is inside the root");
  }
});

// Enter inside the component never leaves it: it opens inside <form id=spawn>, where an Enter that bubbled would submit the form or reach
// the dialog's Start shortcut. The component's own Enter (the token field saving) still works.
function evPage(over) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new EvNode(t, doc);
  doc.createTextNode = (t) => new Text(t);
  return page(Object.assign({
    document: doc,
    credStoreCreateNode: () => {
      const n = doc.createElement("div");
      n.className = "storecreate";
      n.appendChild(Object.assign(doc.createElement("input"), { type: "password" }));
      const b = doc.createElement("button");
      b.textContent = "Create the encrypted store";
      n.appendChild(b);
      return n;
    },
  }, over));
}
const key = (target, over) => {
  const e = Object.assign({ type: "keydown", key: "Enter", bubbles: true, target }, over);
  const reached = [];
  // the dialog's Start shortcut sits on an ancestor of the host (<form id=spawn>)
  let top = target;
  while (top.parent) top = top.parent;
  top.addEventListener("keydown", () => reached.push(1));
  target.dispatchEvent(e);
  return { e, reached };
};

test("Enter in the token field saves (once per press) and goes no further, with or without Ctrl/Cmd", async () => {
  const box = evPage({ script: { ["PUT /api/store/values/" + ID]: null } });
  const form = box.document.createElement("form");
  const host = box.document.createElement("div");
  form.appendChild(host);
  await box.boxLoginMount(host, {});
  let saves = 0;
  const save = button(host, "Save token");
  const own = save.onclick;
  save.onclick = (...a) => { saves++; return own(...a); };
  for (const mod of [{}, { ctrlKey: true }, { metaKey: true }]) {
    field(host).value = "";
    const { e, reached } = key(field(host), mod);
    assert.strictEqual(e.defaultPrevented, true);
    assert.strictEqual(e.propagationStopped, true);
    assert.strictEqual(reached.length, 0, "the form never sees it");
  }
  assert.strictEqual(saves, 3, "the field's own Enter handler still ran (Save clicked each time)");
  await tick();
});

test("Enter in a store-form input is prevented and stopped; a button keeps its own Enter", async () => {
  const box = evPage({ storeState: { initialized: false }, server: { initialized: false } });
  const host = box.document.createElement("div");
  await box.boxLoginMount(host, {});
  const inp = field(host);
  for (const mod of [{}, { ctrlKey: true }]) {
    const { e, reached } = key(inp, mod);
    assert.strictEqual(e.defaultPrevented, true);
    assert.strictEqual(e.propagationStopped, true);
    assert.strictEqual(reached.length, 0);
  }
  const btn = all(host, "button")[0];
  btn.tagName = "BUTTON"; // the fake Node has no tagName; a real element does
  const { e } = key(btn, {});
  assert.strictEqual(e.defaultPrevented, false, "a button's Enter activates it");
  assert.strictEqual(key(inp, { key: "a" }).e.defaultPrevented, false, "other keys are untouched");
});

test("Ctrl/Cmd+Enter inside the paste host (New session) never reaches the dialog's Start shortcut", async () => {
  // The real shortcut listener (spawnopts.js; app.js puts it on the form), on a fake <form id=spawn> that holds the real component.
  const app = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
  assert.match(app, /\$\("spawn"\)\.addEventListener\("keydown", spawnSubmitKey\);/, "the Start shortcut listener");
  const opts = fs.readFileSync(path.join(STATIC, "spawnopts.js"), "utf8");
  const at = opts.indexOf("function spawnSubmitKey(");
  const handler = opts.slice(at, opts.indexOf("\n}\n", at) + 2);
  const box = evPage({ script: { ["PUT /api/store/values/" + ID]: null } });
  const spawn = box.document.createElement("form");
  const host = box.document.createElement("div");
  host.id = "spawn-acct-paste";
  spawn.appendChild(host);
  const started = [];
  spawn.requestSubmit = () => started.push(1);
  const ctx = vm.createContext({ $: () => spawn, isSubmitHotkey: (e) => e.key === "Enter" && (e.ctrlKey || e.metaKey), IS_MAC: false });
  const shortcut = vm.runInContext("(" + handler + ")", ctx);
  spawn.addEventListener("keydown", (e) => shortcut.call(spawn, e));
  // control: the shortcut does start from a plain field of the form
  const plain = box.document.createElement("input");
  spawn.appendChild(plain);
  plain.dispatchEvent({ type: "keydown", key: "Enter", ctrlKey: true, bubbles: true });
  assert.strictEqual(started.length, 1, "control: the form's own fields still start a session");
  started.length = 0;
  await box.boxLoginMount(host, {});
  field(host).value = "";
  for (const mod of [{ ctrlKey: true }, { metaKey: true }, {}]) field(host).dispatchEvent(Object.assign({ type: "keydown", key: "Enter", bubbles: true }, mod));
  assert.strictEqual(started.length, 0, "no session starts from the token field");
  await tick();
});

test("every .boxlogin root the component draws guards Enter: the paste form, the store form and the store read error", async () => {
  const roots = [];
  for (const over of [{}, { storeState: { initialized: false }, server: { initialized: false } }, { storeState: { initialized: false }, refreshOK: false }]) {
    const box = evPage(over);
    const host = box.document.createElement("div");
    await box.boxLoginMount(host, {});
    const root = all(host, "div").find((d) => d.className === "boxlogin");
    assert.ok(root, "a .boxlogin root");
    const { e, reached } = key(root.children[0], {});
    assert.strictEqual(e.defaultPrevented, true);
    assert.strictEqual(e.propagationStopped, true);
    assert.strictEqual(reached.length, 0);
    roots.push(root);
  }
  assert.strictEqual(roots.length, 3);
});
