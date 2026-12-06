"use strict";
// restartNeedsCopy (#414 R29): a refused Restart that the copy dialog turns into a start of another project passes the old
// session's options and account through the widening rule (spawnTouchedPlan); the same project sends them as they were.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");

function fnSrc(name) {
  const m = new RegExp("(async )?function " + name + "\\s*\\(").exec(APP);
  assert.ok(m, name + " not found in app.js");
  const open = APP.indexOf("{", APP.indexOf(")", m.index));
  let depth = 0;
  for (let i = open; i < APP.length; i++) {
    if (APP[i] === "{") depth++;
    else if (APP[i] === "}" && --depth === 0) return APP.slice(m.index, i + 1);
  }
  throw new Error("unbalanced braces in " + name);
}

// The page's globals restartNeedsCopy reads, stubbed; spawnform.js is the real one (spawnTouchedPlan, spawnTouchedNote, spawnPayload).
function world(over) {
  const sent = [];
  const toasts = [];
  const box = Object.assign({
    sent, toasts,
    profiles: [], accountsCache: [],
    copyDialogRun: async () => ({ dir: "/home/u/box-clones/repo" }),
    spawnSession: async (req) => { sent.push(req); },
    showToast: (t, o) => { toasts.push([t, o]); },
    window: { HOME_DIR: "/home/u" },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("spawnform.js").replace(/if \(typeof module[\s\S]*$/, ""), { filename: "spawnform.js" }).runInContext(ctx);
  new vm.Script(fnSrc("restartNeedsCopy"), { filename: "app.js#restartNeedsCopy" }).runInContext(ctx);
  return { box, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const permDef = (value) => ({ key: "permission_mode", type: "choice", value });
const refusal = { repo: "/home/u/repo" };
// Objects built inside the vm have the vm's prototypes; compare them as plain data.
const plain = (x) => JSON.parse(JSON.stringify(x));

test("restartNeedsCopy: the same project sends the old session's options and account as they were, with no note", async () => {
  const t = world({
    profiles: [{ name: "claude", claude: true, options: [permDef("manual")] }],
    copyDialogRun: async () => ({ dir: "/home/u/box-clones/repo" }),
  });
  const s = { id: "s1", agent: "claude", name: "n", options: { permission_mode: "bypassPermissions" }, account: "work" };
  await t.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(t.box.sent.length, 1);
  assert.strictEqual(t.box.sent[0].agent, "claude");
  assert.deepStrictEqual(plain(t.box.sent[0].options), { permission_mode: "bypassPermissions" });
  assert.strictEqual(t.box.sent[0].account, "work");
  assert.strictEqual(t.box.toasts.length, 0);
});

test("restartNeedsCopy: r.profile equal to the old agent is the same project", async () => {
  const t = world({
    profiles: [{ name: "claude", claude: true, options: [permDef("manual")] }],
    copyDialogRun: async () => ({ profile: "claude", dir: "/home/u/box-clones/repo" }),
  });
  await t.box.restartNeedsCopy({ id: "s1", agent: "claude", name: "n", options: { permission_mode: "bypassPermissions" }, account: "work" }, refusal);
  assert.deepStrictEqual(plain(t.box.sent[0].options), { permission_mode: "bypassPermissions" });
  assert.strictEqual(t.box.sent[0].account, "work");
});

test("restartNeedsCopy: another project drops a less strict mode and a wider account (left out of the request) and names them in a toast", async () => {
  const t = world({
    profiles: [
      { name: "claude", claude: true, options: [permDef("manual")] },
      { name: "claude-copy", claude: true, account: "locked", options: [permDef("manual")] },
    ],
    accountsCache: [{ name: "locked", inherit_personal: false }],
    copyDialogRun: async () => ({ profile: "claude-copy", dir: "/home/u/box-clones/repo" }),
  });
  const s = { id: "s1", agent: "claude", name: "n", options: { permission_mode: "bypassPermissions", model: "opus" }, account: "default" };
  await t.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(t.box.sent.length, 1);
  const req = t.box.sent[0];
  assert.strictEqual(req.agent, "claude-copy");
  assert.deepStrictEqual(plain(req.options), { model: "opus" }, "the widening mode is omitted, the harmless option stays");
  assert.ok(!("permission_mode" in req.options));
  assert.ok(!("account" in req), "no account on the wire: the project's own applies");
  assert.strictEqual(t.box.toasts.length, 1);
  assert.strictEqual(t.box.toasts[0][0], "Not kept for claude-copy: Permission mode Bypass, Agent account default. Its own setting is stricter; choose again if this session needs it.");
});

test("restartNeedsCopy: another project keeps an equal or stricter mode and an account that does not widen", async () => {
  const t = world({
    profiles: [
      { name: "claude", claude: true, options: [permDef("manual")] },
      { name: "claude-copy", claude: true, account: "default", options: [permDef("auto")] },
    ],
    copyDialogRun: async () => ({ profile: "claude-copy", dir: "/home/u/box-clones/repo" }),
  });
  await t.box.restartNeedsCopy({ id: "s1", agent: "claude", name: "n", options: { permission_mode: "plan" }, account: "default" }, refusal);
  assert.deepStrictEqual(plain(t.box.sent[0].options), { permission_mode: "plan" });
  assert.strictEqual(t.box.sent[0].account, "default");
  assert.strictEqual(t.box.toasts.length, 0);
});

test("restartNeedsCopy: a backed-out dialog or Host starts nothing", async () => {
  for (const r of [null, { host: true }]) {
    const t = world({ copyDialogRun: async () => r });
    await t.box.restartNeedsCopy({ id: "s1", agent: "claude", name: "n", options: {}, account: "" }, refusal);
    assert.strictEqual(t.box.sent.length, 0);
  }
});
