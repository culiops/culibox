"use strict";
// Welcome's repaint rules (batch C Task 12): C-L5 (no repaint while batch A's paste component is mounted in step 1) and C-L6
// (the store going locked -> unlocked re-reads the account list and the profiles, then repaints). app.js needs a browser, so the
// functions are cut out of its source and run over stubs.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const APP = fs.readFileSync(path.join(__dirname, "..", "static", "app.js"), "utf8");
function fnSource(name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(APP);
  assert.ok(m, name + " not found");
  const open = APP.indexOf("{", APP.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return APP.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}
const tick = () => new Promise((r) => setImmediate(r));

// A Welcome node as emptyFirstEl draws it: the token form host inside step 1.
function welcomeNodeFor() {
  const doc = { createElement: (t) => new Node(t, doc) };
  const root = new Node("div", doc);
  const host = new Node("div", doc);
  host.className = "empst-token-form";
  root.append(host);
  return root;
}

function page({ desktop = true, tabs = [], accountsCache = [] } = {}) {
  const log = [];
  const ctx = vm.createContext({
    drawerDesktop: () => desktop, cells: [{ tabs }], accountsCache, console, Promise,
    key: "k1", node: welcomeNodeFor(),
    emptyStateInput: () => ({}),
    emptyStateModel: () => ({ kind: ctx.kind || "first", profiles: [] }),
    emptyStateKey: () => ctx.key,
    emptyFirstEl: () => { log.push("first"); return ctx.node; }, emptyNoneEl: () => { log.push("none"); return ctx.node; },
    renderGrid: () => log.push("renderGrid"),
    fetchAccounts: async () => { log.push("accounts"); }, refreshProfilesQuiet: async () => { log.push("profiles"); },
    emptyShownKey: "",
  });
  vm.runInContext("var welcomeTokenOpen = false, welcomeNode = null, welcomeForm = null, welcomeFormMounting = false, welcomeShown = false, welcomeAccountsAsked = false;\n" + ["welcomeHeld", "desktopEmptyState", "welcomeStoreUnlocked", "refreshEmptyState"].map(fnSource).join("\n"), ctx);
  return { ctx, log };
}

// What the click handler sets when it mounts the component into the node on screen, with a field in the host.
function openForm(ctx) {
  const host = ctx.node.querySelector(".empst-token-form");
  host.append(Object.assign(new Node("input", ctx.node.doc), {}));
  ctx.host = host;
  vm.runInContext("welcomeTokenOpen = true; welcomeNode = node; welcomeForm = host", ctx);
}

test("C-L5: a key change while the paste component is mounted does not repaint; after it closes, it does", () => {
  const { ctx, log } = page();
  ctx.desktopEmptyState(); // Welcome drawn, key k1
  log.length = 0;
  ctx.key = "k2";
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"], "a key change repaints");
  log.length = 0;
  openForm(ctx); // the component is mounted
  ctx.key = "k3";
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, [], "held while the form is open: no renderGrid");
  vm.runInContext("welcomeTokenOpen = false", ctx); // onSaved / onCancel clear it, then repaint
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"]);
});

test("a freshly drawn Welcome has no component in it, so a stale hold is dropped", () => {
  const { ctx } = page();
  vm.runInContext("welcomeTokenOpen = true", ctx); // a hold with no node and no form behind it
  ctx.desktopEmptyState();
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
});

test("I1: renderGrid while the component is open gets the same Welcome node back, even if the key changed; closing repaints", () => {
  const { ctx, log } = page();
  const first = ctx.desktopEmptyState();
  ctx.node = welcomeNodeFor(); // what a rebuild would draw
  ctx.host = null;
  const shown = ctx.node;
  // the click handler's state, on the node on screen
  const onScreen = first;
  ctx.node = onScreen;
  openForm(ctx);
  ctx.node = shown; // emptyFirstEl would now return a different node
  ctx.key = "k2";
  log.length = 0;
  assert.strictEqual(ctx.desktopEmptyState(), onScreen, "the node on screen, with the typed field, is handed back");
  assert.strictEqual(ctx.desktopEmptyState(), onScreen, "and again on the next direct renderGrid");
  assert.ok(!log.includes("first"), "Welcome was not rebuilt");
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), true, "the hold survives");
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, [], "still held: no repaint");
  // closed: the key it was drawn for is the old one, so the repaint happens
  vm.runInContext("welcomeTokenOpen = false", ctx);
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"]);
});

test("I1: leaving the desktop drops Welcome, its form and the hold (no Welcome on the phone)", () => {
  const { ctx } = page();
  const first = ctx.desktopEmptyState();
  ctx.node = first;
  openForm(ctx);
  ctx.drawerDesktop = () => false;
  assert.strictEqual(ctx.desktopEmptyState(), null);
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
  assert.strictEqual(vm.runInContext("welcomeNode", ctx), null);
  assert.strictEqual(vm.runInContext("welcomeForm", ctx), null);
  ctx.drawerDesktop = () => true;
  ctx.node = welcomeNodeFor();
  assert.strictEqual(ctx.desktopEmptyState(), ctx.node, "back on the desktop: a fresh Welcome, not the old node");
});

test("I1: a pane opening ends Welcome and the hold", () => {
  const { ctx } = page();
  ctx.node = ctx.desktopEmptyState();
  openForm(ctx);
  ctx.cells[0].tabs.push({});
  assert.strictEqual(ctx.desktopEmptyState(), null);
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
});

test("macOS shape: after the store is made the paste field appears in the same host and renderGrid keeps the node and the typed value", () => {
  const { ctx, log } = page();
  const first = ctx.desktopEmptyState();
  ctx.node = first;
  openForm(ctx);
  ctx.host.replaceChildren(new Node("button", first.doc)); // the store form: a button, no field
  assert.strictEqual(vm.runInContext("welcomeHeld()", ctx), false);
  const field = new Node("input", first.doc); // Create finished: the paste field
  ctx.host.replaceChildren(field);
  field.value = "sk-ant-typed";
  ctx.node = welcomeNodeFor();
  ctx.key = "k2";
  log.length = 0;
  assert.strictEqual(ctx.desktopEmptyState(), first, "same Welcome node");
  assert.strictEqual(first.querySelector("input").value, "sk-ant-typed", "the typed value is still there");
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, [], "no repaint");
});

test("I2: a hold whose component has no field left (nothing to type in) drops itself", () => {
  const { ctx, log } = page();
  ctx.node = ctx.desktopEmptyState();
  openForm(ctx);
  ctx.host.replaceChildren(); // the mount finished with only an error line
  ctx.key = "k2";
  log.length = 0;
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"], "Welcome repaints again");
});

test("Welcome asks for the account list once when it has none, and repaints when it answers", async () => {
  const { ctx, log } = page({ accountsCache: [] });
  ctx.desktopEmptyState();
  ctx.desktopEmptyState();
  await tick();
  assert.deepStrictEqual(log.filter((x) => x === "accounts"), ["accounts"], "once");
  const loaded = page({ accountsCache: [{ name: "default" }] });
  loaded.ctx.desktopEmptyState();
  await tick();
  assert.ok(!loaded.log.includes("accounts"), "nothing to ask when the list is here");
  const none = page({ accountsCache: [] });
  none.ctx.kind = "none";
  none.ctx.desktopEmptyState();
  await tick();
  assert.ok(!none.log.includes("accounts"), "only Welcome needs it");
});

test("C-L6: the store unlocking while Welcome shows re-reads accounts and profiles, then repaints; not on other screens", async () => {
  const { ctx, log } = page();
  ctx.desktopEmptyState();
  log.length = 0;
  ctx.key = "k2"; // what the re-read changed: Welcome now says the token is set
  ctx.welcomeStoreUnlocked();
  await tick();
  assert.deepStrictEqual(log.slice(0, 2).sort(), ["accounts", "profiles"]);
  assert.strictEqual(log[2], "renderGrid");
  const off = page();
  off.ctx.kind = "none";
  off.ctx.desktopEmptyState();
  off.log.length = 0;
  off.ctx.welcomeStoreUnlocked();
  await tick();
  assert.deepStrictEqual(off.log, []);
  const phone = page({ desktop: false });
  phone.ctx.welcomeStoreUnlocked();
  await tick();
  assert.deepStrictEqual(phone.log, []);
});
