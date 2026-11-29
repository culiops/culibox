"use strict";
// Welcome's repaint rules (batch C Task 12): C-L5 (no repaint while batch A's paste component is mounted in step 1) and C-L6
// (the store going locked -> unlocked re-reads the account list and the profiles, then repaints). app.js needs a browser, so the
// functions are cut out of its source and run over stubs.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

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

function page({ desktop = true, tabs = [], accountsCache = [] } = {}) {
  const log = [];
  const ctx = vm.createContext({
    drawerDesktop: () => desktop, cells: [{ tabs }], accountsCache, console, Promise,
    key: "k1", node: { first: true },
    emptyStateInput: () => ({}),
    emptyStateModel: () => ({ kind: ctx.kind || "first", profiles: [] }),
    emptyStateKey: () => ctx.key,
    emptyFirstEl: () => { log.push("first"); return ctx.node; }, emptyNoneEl: () => { log.push("none"); return ctx.node; },
    renderGrid: () => log.push("renderGrid"),
    fetchAccounts: async () => { log.push("accounts"); }, refreshProfilesQuiet: async () => { log.push("profiles"); },
    emptyShownKey: "",
  });
  vm.runInContext("var welcomeTokenOpen = false, welcomeShown = false, welcomeAccountsAsked = false;\n" + ["desktopEmptyState", "welcomeStoreUnlocked", "refreshEmptyState"].map(fnSource).join("\n"), ctx);
  return { ctx, log };
}

test("C-L5: a key change while the paste component is mounted does not repaint; after it closes, it does", () => {
  const { ctx, log } = page();
  ctx.desktopEmptyState(); // Welcome drawn, key k1
  log.length = 0;
  ctx.key = "k2";
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"], "a key change repaints");
  log.length = 0;
  vm.runInContext("welcomeTokenOpen = true", ctx); // the component is mounted
  ctx.key = "k3";
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, [], "held while the form is open: no renderGrid");
  vm.runInContext("welcomeTokenOpen = false", ctx); // onSaved / onCancel clear it, then repaint
  ctx.refreshEmptyState();
  assert.deepStrictEqual(log, ["renderGrid"]);
});

test("a freshly drawn Welcome has no component in it, so a stale hold is dropped", () => {
  const { ctx } = page();
  vm.runInContext("welcomeTokenOpen = true", ctx);
  ctx.desktopEmptyState();
  assert.strictEqual(vm.runInContext("welcomeTokenOpen", ctx), false);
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
