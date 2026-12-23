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
const COPYDIALOG = read("copydialog.js");

function fnSrc(name, src) {
  src = src || APP;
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

// The page's globals restartNeedsCopy reads, stubbed; spawnform.js is the real one (spawnTouchedPlan, spawnTouchedNote, spawnPayload).
function world(over) {
  const sent = [];
  const toasts = [];
  const deleted = [];
  let refreshed = 0;
  checkFixtures((over && over.profiles) || []);
  const box = Object.assign({
    sent, toasts, deleted, spawnResult: undefined,
    api: async (p, op) => { deleted.push([p, op && op.method]); return null; }, // cdRollback's DELETE
    refreshProfilesQuiet: () => { refreshed++; },
    profiles: [], accountsCache: [], acctCanonical: require("../static/accounts.js").acctCanonical,
    copyDialogRun: async () => ({ dir: "/home/u/box-clones/repo" }),
    spawnSession: async (req) => { sent.push(req); return over && "spawnResult" in over ? over.spawnResult : { id: "new" }; },
    showToast: (t, o) => { toasts.push([t, o]); },
    window: { HOME_DIR: "/home/u" },
  }, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(read("spawnpreview.js").replace(/if \(typeof module[\s\S]*$/, ""), { filename: "spawnpreview.js" }).runInContext(ctx); // profHasAgentLogin: the capability spawnTouchedPlan gates an account on
  new vm.Script(read("spawnform.js").replace(/if \(typeof module[\s\S]*$/, ""), { filename: "spawnform.js" }).runInContext(ctx);
  for (const n of ["cdRollbackOK", "cdRollback"]) new vm.Script(fnSrc(n, COPYDIALOG), { filename: "copydialog.js#" + n }).runInContext(ctx); // the real helpers New session's rollback uses
  new vm.Script(fnSrc("restartNeedsCopy"), { filename: "app.js#restartNeedsCopy" }).runInContext(ctx);
  return { box, refreshed: () => refreshed, run: (code) => new vm.Script(code).runInContext(ctx) };
}

const { profHasAgentLogin } = require("../static/spawnpreview.js");
// Fixtures marked `claude: true` must take an agent account by the capability the page asks, and the plain one must not: if what
// marks an agent changes, this fails here instead of turning the fixtures into other commands.
const checkFixtures = (profiles) => { for (const p of profiles) assert.strictEqual(profHasAgentLogin(p), p.bin !== "sh", "fixture " + p.name + ": agent account capability"); };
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
    // The default account's tick is on (an existing install): it brings the personal config, so it is wider than "locked" (R19).
    accountsCache: [{ name: "default", default: true, inherit_personal: true }, { name: "locked", inherit_personal: false }],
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

test("restartNeedsCopy: a target the page does not list carries nothing (fails closed), and no note is shown", async () => {
  // The old project is manual and stricter than nothing: its profile is no stand-in for the unlisted target.
  const t = world({
    profiles: [{ name: "claude", claude: true, options: [permDef("bypassPermissions")] }],
    copyDialogRun: async () => ({ profile: "ghost", dir: "/home/u/box-clones/repo" }),
  });
  const s = { id: "s1", agent: "claude", name: "n", options: { permission_mode: "auto", model: "opus" }, account: "work" };
  await t.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(t.box.sent.length, 1);
  const req = t.box.sent[0];
  assert.strictEqual(req.agent, "ghost");
  assert.deepStrictEqual(plain(req.options), {});
  assert.ok(!("account" in req));
  assert.strictEqual(t.box.toasts.length, 0, "nothing was compared, so the 'its own setting is stricter' note does not apply");
});

test("restartNeedsCopy: an unlisted target with nothing to carry sends nothing and says nothing", async () => {
  const t = world({ copyDialogRun: async () => ({ profile: "ghost", dir: "/home/u/box-clones/repo" }) });
  await t.box.restartNeedsCopy({ id: "s1", agent: "claude", name: "n", options: {}, account: "" }, refusal);
  assert.strictEqual(t.box.sent.length, 1);
  assert.strictEqual(t.box.toasts.length, 0);
});

test("restartNeedsCopy: the note shows only after the start worked: not when it was declined (null) or failed", async () => {
  const mk = (over) => world(Object.assign({
    profiles: [{ name: "claude", claude: true, options: [permDef("manual")] }, { name: "claude-copy", claude: true, options: [permDef("manual")] }],
    copyDialogRun: async () => ({ profile: "claude-copy", dir: "/home/u/box-clones/repo" }),
  }, over));
  const s = { id: "s1", agent: "claude", name: "n", options: { permission_mode: "bypassPermissions" }, account: "" };
  const declined = mk({ spawnResult: null });
  await declined.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(declined.box.sent.length, 1);
  assert.strictEqual(declined.box.toasts.length, 0);
  const failed = mk({ spawnSession: async () => { throw new Error("boom"); } });
  await failed.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(failed.box.toasts.length, 1);
  assert.deepStrictEqual(plain(failed.box.toasts[0]), ["Start failed: boom", { error: true }]);
  const ok = mk({});
  await ok.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(ok.box.toasts.length, 1);
  assert.match(ok.box.toasts[0][0], /^Not kept for claude-copy: Permission mode Bypass\./);
});

test("restartNeedsCopy: a bool option the old session turned on is dropped when the target has it off, and kept when the target has it on", async () => {
  const boolDef = (value) => ({ key: "verbose", label: "Verbose", type: "bool", value });
  const mk = (value) => world({
    profiles: [{ name: "claude", claude: true, options: [boolDef(false)] }, { name: "other", claude: true, options: [boolDef(value)] }],
    copyDialogRun: async () => ({ profile: "other", dir: "/home/u/box-clones/repo" }),
  });
  const s = { id: "s1", agent: "claude", name: "n", options: { verbose: true }, account: "" };
  const off = mk(false);
  await off.box.restartNeedsCopy(s, refusal);
  assert.ok(!("verbose" in off.box.sent[0].options));
  assert.strictEqual(off.box.toasts[0][0], "Not kept for other: Verbose on. Its own setting is stricter; choose again if this session needs it.");
  const on = mk(true);
  await on.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(on.box.sent[0].options.verbose, true);
  assert.strictEqual(on.box.toasts.length, 0);
});

test("restartNeedsCopy: an account is kept, never dropped, on a target that does not take an account", async () => {
  // Behaviour, not the capability's name: a target with no agent account (a plain command) has no personal config for one to widen.
  const t = world({
    profiles: [{ name: "claude", claude: true, options: [] }, { name: "shell", bin: "sh", options: [] }],
    accountsCache: [{ name: "work", inherit_personal: true }],
    copyDialogRun: async () => ({ profile: "shell", dir: "/home/u/box-clones/repo" }),
  });
  await t.box.restartNeedsCopy({ id: "s1", agent: "claude", name: "n", options: {}, account: "work" }, refusal);
  assert.strictEqual(t.box.sent[0].account, "work");
  assert.strictEqual(t.box.toasts.length, 0);
});

test("restartNeedsCopy: a project this call's dialog made is deleted when its start fails, and kept when the start worked", async () => {
  const mk = (over) => world(Object.assign({
    profiles: [{ name: "claude", claude: true, options: [permDef("manual")] }, { name: "repo", claude: true, options: [permDef("manual")] }],
    copyDialogRun: async () => ({ profile: "repo", dir: "/home/u/box-clones/repo", rev: "r1", created: true }),
  }, over));
  const s = { id: "s1", agent: "claude", name: "n", options: {}, account: "" };
  const refused = () => { throw Object.assign(new Error("no box"), { status: 503, body: { error: "no box" } }); };
  // made + failed (CuliBox's own refusal): deleted at the rev it was made at, and the list refreshes.
  const failed = mk({ spawnSession: async () => refused() });
  await failed.box.restartNeedsCopy(s, refusal);
  assert.deepStrictEqual(plain(failed.box.deleted), [["/api/profiles/repo?rev=r1", "DELETE"]]);
  assert.strictEqual(failed.refreshed(), 1);
  assert.strictEqual(failed.box.toasts.length, 1);
  assert.strictEqual(failed.box.toasts[0][0], "Start failed: no box");
  // made + declined (null: nothing started): deleted.
  const declined = mk({ spawnResult: null });
  await declined.box.restartNeedsCopy(s, refusal);
  assert.deepStrictEqual(plain(declined.box.deleted), [["/api/profiles/repo?rev=r1", "DELETE"]]);
  // made + failed with no JSON reason (the session may have started): kept.
  const unsure = mk({ spawnSession: async () => { throw new Error("network"); } });
  await unsure.box.restartNeedsCopy(s, refusal);
  assert.deepStrictEqual(plain(unsure.box.deleted), []);
  // made + ok: kept.
  const ok = mk({});
  await ok.box.restartNeedsCopy(s, refusal);
  assert.strictEqual(ok.box.sent.length, 1);
  assert.deepStrictEqual(plain(ok.box.deleted), []);
  assert.strictEqual(ok.refreshed(), 0);
});

test("restartNeedsCopy: a project that existed before is never deleted by a failed start", async () => {
  const mk = (over, r) => world(Object.assign({
    profiles: [{ name: "claude", claude: true, options: [permDef("manual")] }, { name: "repo", claude: true, options: [permDef("manual")] }],
    copyDialogRun: async () => r,
    spawnSession: async () => { throw Object.assign(new Error("no box"), { status: 503, body: { error: "no box" } }); },
  }, over));
  const s = { id: "s1", agent: "claude", name: "n", options: {}, account: "" };
  for (const r of [
    { profile: "repo", dir: "/home/u/box-clones/repo" }, // a used or converted project: no created flag
    { dir: "/home/u/box-clones/repo" }, // the same project, converted
    { profile: "repo", dir: "/home/u/box-clones/repo", rev: "r1", created: false },
  ]) {
    const t = mk({}, r);
    await t.box.restartNeedsCopy(s, refusal);
    assert.strictEqual(t.box.toasts.length, 1);
    assert.deepStrictEqual(plain(t.box.deleted), [], JSON.stringify(r));
  }
});
