"use strict";
// New session opens on the profile's last model, effort and account (U2, Task 4): applySpawnCarry and spawnSession's record,
// cut out of app.js (the page itself, not exported) and run on the fake DOM with the real spawnform.js, profileform.js and
// wspicker.js beside them. Stood in: the profile, the accounts, the fake localStorage and the few page globals the functions call.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const { segValue } = require("../static/profileform.js");

const STATIC = path.join(__dirname, "..", "static");
const APP = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
function appFn(name) {
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(APP);
  assert.ok(m, name + " is in app.js");
  return APP.slice(m.index, APP.indexOf("\n}\n", m.index) + 2);
}
function appConst(name) {
  const m = new RegExp("^const " + name + " = .*;$", "m").exec(APP);
  assert.ok(m, name + " is in app.js");
  return m[0];
}

const MODEL = { key: "model", label: "Model", type: "enum", choices: ["sonnet", "opus", "haiku"], value: "" };
const EFFORT = { key: "effort", label: "Effort", type: "enum", choices: ["low", "medium", "high"], value: "" };
const MODE = (value) => ({ key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"], value });
const prof = (mode, over) => Object.assign({ name: "p", claude: true, accepts_prompt: true, options: [MODEL, EFFORT, MODE(mode)] }, over);
const KEY = "agent-box:spawnChoices";
const stored = (profiles) => JSON.stringify({ v: 1, profiles });

// A page with the profile `profile`, a fake localStorage seeded from `seed`, and the dialog's pieces. `desktop` is what
// drawerDesktop() says; `setItemThrows` makes every write throw, as a full storage does.
function page(profile, seed, { desktop = true, setItemThrows = false, accounts = [] } = {}) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const els = {};
  for (const id of ["spawn", "options", "effort-slot", "effort-row", "spawn-adv", "spawn-prompt-row", "spawn-replies-row", "spawn-replyable", "spawn-bypass-warn", "spawn-carry-note"]) els[id] = new Node("div", doc);
  els["spawn-carry-note"].hidden = true;
  els.spawn.append(els["effort-slot"], els.options);
  const store = Object.assign({}, seed || {});
  const box = {
    document: doc, console, repliesEnabled: true,
    $: (id) => els[id] || null,
    drawerDesktop: () => desktop,
    profiles: [profile],
    currentProfile: () => profile,
    spawnWhere: () => ({ runtime: "box", clone: true }),
    updateRuntimeWarning() {},
    accountsCache: accounts, acctCanonical: require("../static/accounts.js").acctCanonical,
    localStorage: {
      getItem: (k) => (Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null),
      setItem: (k, v) => { if (setItemThrows) throw new Error("QuotaExceededError"); store[k] = String(v); },
    },
    api: () => Promise.resolve({ id: "s1", name: "n" }),
    closePage: () => true,
    refreshSessions: () => Promise.resolve(),
    openTerminal() {},
    deskStorage: () => ({}),
    readRecent: () => [],
    writeRecent() {},
    pushRecentProfile: () => [],
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["spawnform.js", "profileform.js", "wspicker.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  const code = [appConst("LAST_SPAWN_KEY"), appConst("RECENT_WS_KEY")].concat(
    ["renderOptions", "getOptions", "optCtrlValue", "dialogOptions", "syncCritRmRow", "syncSpawnExtras", "buildSeg", "isEffortOptionKey", "spawnCarryNoteSet", "applySpawnCarry", "spawnSession", "loadRecentWorkspaces", "loadLastSpawn"].map(appFn),
  ).join("\n");
  new vm.Script(code, { filename: "app.js" }).runInContext(ctx);
  els["spawn-replyable"].checked = true;
  const at = (sel) => els.spawn.querySelector(sel);
  return { box, els, ctx, at, store, run: (c) => new vm.Script(c).runInContext(ctx) };
}
const note = (t) => t.els["spawn-carry-note"];
const entry = (options, account) => stored({ p: { t: 1, options, account: account || "" } });

test("applySpawnCarry: the desktop dialog opens on the profile's last model and effort, and resets a wider mode with the note", () => {
  const t = page(prof("manual"), { [KEY]: entry({ model: "opus", effort: "high", permission_mode: "bypassPermissions" }) });
  t.run("renderOptions(); applySpawnCarry()");
  assert.strictEqual(t.at('[data-key="model"]').value, "opus");
  assert.strictEqual(segValue(t.at('[data-key="effort"]')), "high");
  assert.strictEqual(segValue(t.at('[data-key="permission_mode"]')), "manual");
  assert.strictEqual(note(t).hidden, false);
  assert.match(note(t).textContent, /Permission mode Bypass/);
});

test("applySpawnCarry: a narrower mode is carried, with no note", () => {
  const t = page(prof("auto"), { [KEY]: entry({ permission_mode: "plan" }) });
  t.run("renderOptions(); applySpawnCarry()");
  assert.strictEqual(segValue(t.at('[data-key="permission_mode"]')), "plan");
  assert.strictEqual(t.run("getOptions()").permission_mode, "plan");
  assert.strictEqual(note(t).hidden, true);
  assert.strictEqual(note(t).textContent, "");
});

test("applySpawnCarry: on the phone nothing is applied and the note stays hidden", () => {
  const t = page(prof("manual"), { [KEY]: entry({ model: "opus" }) }, { desktop: false });
  t.run("renderOptions()");
  const before = t.box.optCtrlValue(t.at('[data-key="model"]'));
  assert.strictEqual(t.run("applySpawnCarry()"), undefined);
  assert.strictEqual(t.box.optCtrlValue(t.at('[data-key="model"]')), before);
  assert.notStrictEqual(t.box.optCtrlValue(t.at('[data-key="model"]')), "opus");
  assert.strictEqual(note(t).hidden, true);
});

test("applySpawnCarry: no entry for the profile leaves the defaults and hides a note left by the profile before", () => {
  const t = page(prof("manual"), { [KEY]: stored({ other: { t: 1, options: { model: "opus" }, account: "" } }) });
  t.run("renderOptions()");
  note(t).textContent = "left over";
  note(t).hidden = false;
  assert.strictEqual(t.run("applySpawnCarry()"), undefined);
  assert.notStrictEqual(t.at('[data-key="model"]').value, "opus");
  assert.strictEqual(note(t).hidden, true);
  assert.strictEqual(note(t).textContent, "");
});

test("applySpawnCarry: a profile named like an Object.prototype key has no entry", () => {
  const t = page(prof("manual", { name: "constructor" }), { [KEY]: stored({}) });
  t.run("renderOptions()");
  assert.doesNotThrow(() => t.run("applySpawnCarry()"));
  assert.strictEqual(t.run("applySpawnCarry()"), undefined);
  assert.strictEqual(note(t).hidden, true);
  const u = page(prof("manual", { name: "__proto__" }), { [KEY]: stored({}) });
  u.run("renderOptions()");
  assert.strictEqual(u.run("applySpawnCarry()"), undefined);
  assert.strictEqual(note(u).hidden, true);
});

test("applySpawnCarry: a storage that cannot be read, or holds junk, is no entry and never throws", () => {
  const t = page(prof("manual"), { [KEY]: "{not json" });
  t.run("renderOptions()");
  assert.strictEqual(t.run("applySpawnCarry()"), undefined);
  assert.strictEqual(note(t).hidden, true);
  const u = page(prof("manual"), {});
  u.box.localStorage.getItem = () => { throw new Error("denied"); };
  u.run("renderOptions()");
  assert.strictEqual(u.run("applySpawnCarry()"), undefined);
});

test("applySpawnCarry: the last account is returned, unless it brings personal config the profile's own account does not", () => {
  const plain = { name: "work" };
  const t = page(prof("manual", { account: "other" }), { [KEY]: entry({}, "work") }, { accounts: [plain, { name: "other" }] });
  t.run("renderOptions()");
  assert.strictEqual(t.run("applySpawnCarry()"), "work");
  assert.strictEqual(note(t).hidden, true);
  const u = page(prof("manual", { account: "other" }), { [KEY]: entry({}, "home") }, { accounts: [{ name: "other" }, { name: "home", inherit_personal: true }] });
  u.run("renderOptions()");
  assert.strictEqual(u.run("applySpawnCarry()"), undefined, "reset to the profile's own account");
  assert.match(note(u).textContent, /Agent account home/);
});

test("applySpawnCarry: a ticked capability is never carried, and a Bypass start whose legacy bool the mode owns gives one note", async () => {
  const LEGACY = { key: "yolo", label: "Bypass permissions", type: "bool", value: false, bypass: true };
  const t = page(prof("manual", { options: [MODEL, EFFORT, MODE("manual"), LEGACY, { key: "skip_critical_rm_prompt", label: "Skip the critical-rm prompt", type: "bool", value: false, tier: "box" }] }), {});
  t.run("renderOptions()");
  // Start in Bypass, with the legacy bool ticked beside it and the capability on.
  await t.box.spawnSession({ agent: "p", options: { model: "opus", permission_mode: "bypassPermissions", yolo: true, skip_critical_rm_prompt: true } }, { toast: false, remember: true });
  const kept = JSON.parse(t.store[KEY]).profiles.p.options;
  assert.ok(!("yolo" in kept), "the legacy bool the Permission mode owns is not recorded");
  assert.strictEqual(kept.skip_critical_rm_prompt, true);
  t.run("renderOptions(); applySpawnCarry()");
  assert.strictEqual(t.at('[data-key="model"]').value, "opus");
  assert.strictEqual(t.at('[data-key="skip_critical_rm_prompt"]').checked, false, "the capability is back on the profile's setting");
  const text = note(t).textContent;
  assert.match(text, /Permission mode Bypass/);
  assert.match(text, /Skip the critical-rm prompt on/);
  assert.doesNotMatch(text, /Bypass permissions on/);
  assert.strictEqual((text.match(/Permission mode/g) || []).length, 1);
});

test("spawnSession records choices only for the dialog, and a full storage never fails the start", async () => {
  const t = page(prof("manual"), {}, { setItemThrows: true });
  const s = await t.box.spawnSession({ agent: "p", cwd: "/w", options: { model: "opus" }, account: "work" }, { toast: false, remember: true });
  assert.strictEqual(s.id, "s1");
  const ok = page(prof("manual"), {});
  await ok.box.spawnSession({ agent: "p", options: { model: "opus" } }, { toast: false });
  assert.strictEqual(ok.store[KEY], undefined, "no remember flag: nothing recorded");
  await ok.box.spawnSession({ agent: "p", options: { model: "opus" }, account: "work" }, { toast: false, remember: true });
  assert.deepStrictEqual(JSON.parse(ok.store[KEY]).profiles.p.options, { model: "opus" });
  assert.strictEqual(JSON.parse(ok.store[KEY]).profiles.p.account, "work");
  assert.ok(!("options" in JSON.parse(ok.store["agent-box:lastSpawn"])), "the last spawn no longer keeps options nobody reads");
  assert.strictEqual(JSON.parse(ok.store["agent-box:lastSpawn"]).cwd, "", "the folder is still remembered");
});

test("spawnSession on the phone records nothing, even for the dialog", async () => {
  const t = page(prof("manual"), {}, { desktop: false });
  await t.box.spawnSession({ agent: "p", options: { model: "opus" } }, { toast: false, remember: true });
  assert.strictEqual(t.store[KEY], undefined);
  assert.strictEqual(JSON.parse(t.store["agent-box:lastSpawn"]).agent, "p", "the last spawn is written as before");
});

test("the wiring in app.js: the submit asks to remember, and both entry points carry before the account is painted", () => {
  assert.match(APP, /spawnSession\(toSend, \{ onCreated: spawnStarted, remember: true \}\)/);
  assert.match(APP, /const spawnStarted = \(s\) => \{ started = true; closeSpawn\(s\); \};/, "the dialog still closes the moment the session exists");
  // R29: the account picked for the previous profile is forgotten first; a planned project's values are drawn last (spawnSyncValues).
  assert.match(APP, /\$\("agent"\)\.addEventListener\("change", \(\) => \{\n {2}if \(globalThis\.spawnResume && !spawnResumePicked\(\)\) return;\n {2}spawnAcctTouched = false;[^\n]*\n {2}renderOptions\(\);\n {2}const carried = applySpawnCarry\(\);\n {2}syncRuntimeField\(\);\n {2}syncSpawnAccount\(carried\);[\s\S]*?\n {2}spawnSyncValues\(true\);[^\n]*\n\}\);/);
  assert.match(APP, /if \(!prefillApplies\) carried = applySpawnCarry\(\);/);
  assert.match(APP, /syncSpawnAccount\(prefillApplies \? prefill\.account : carried\);/);
  assert.match(APP, /if \(prefillApplies\) spawnCarryNoteSet\(""\);/);
});
