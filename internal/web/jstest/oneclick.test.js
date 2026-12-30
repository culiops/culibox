"use strict";
// oneClickPlan: when one click may start a session directly (spec 6.3). Each row of the rule is tested alone: with
// everything else clear, that one condition flips "spawn" to "dialog" (or to the action the row names).
globalThis.repliesEnabled = true;
const test = require("node:test");
const assert = require("node:assert");
const { oneClickPlan } = require("../static/oneclick.js");

const DESK = "/home/u/culibox";
const deskProfile = () => ({
  name: "desk", desk: true, source: "builtin", editable: true, runtime: "box", runtime_asked: "box",
  default_cwd: DESK, claude: true, accepts_prompt: true, replyable: false,
  locked: ["default_cwd", "clone_of"],
});
const otherProfile = () => ({ name: "notes", source: "config", runtime: "box", runtime_asked: "box", default_cwd: "/home/u/notes", claude: true, replyable: false });
const meta = () => ({ box_runtime: "docker", box_unavailable_reason: "", box_next_step: "", box_daemon_reason: "" });
const checkOf = (path, over) => Object.assign({
  path, exists: true, is_dir: true, root: path, would_add: false, add_root_path: path, refused: "",
  box: { ok: true, reason: "", code: "" }, vm_shared: true, git_repo: "", git_worktree: false, git_inside: false, git_home: false, suggested: "",
}, over || {});
const deskOf = (over) => Object.assign({ path: DESK, state: "ours", reason: "", profile: "desk", one_click_profile: "desk", guides_version: "x", needs_vm_restart: false }, over || {});
const deskInput = (over) => Object.assign({
  profile: deskProfile(), desk: deskOf(), meta: meta(), check: checkOf(DESK), boxReady: true, storeLocked: false, isRoot: true,
}, over || {});
const otherInput = (over) => Object.assign(deskInput({ profile: otherProfile(), check: checkOf("/home/u/notes"), desk: deskOf({ state: "absent" }) }), over || {});

test("all clear for Desk: spawn, prefilled with the Desk folder in a box, in place, default options", () => {
  const r = oneClickPlan(deskInput());
  assert.strictEqual(r.action, "spawn");
  assert.deepStrictEqual(r.prefill, { agent: "desk", cwd: DESK, runtime: "box", clone: false, options: {} });
});

test("all clear for another profile: spawn in its default folder, whatever the Desk state is", () => {
  for (const state of ["absent", "ours", "foreign", "invalid", undefined]) {
    const r = oneClickPlan(otherInput({ desk: state === undefined ? null : deskOf({ state }) }));
    assert.strictEqual(r.action, "spawn", String(state));
    assert.deepStrictEqual(r.prefill, { agent: "notes", cwd: "/home/u/notes", runtime: "box", clone: false, options: {} });
  }
});

test("Desk absent: create; invalid: repair; each carries the prefill", () => {
  const a = oneClickPlan(deskInput({ desk: deskOf({ state: "absent" }), check: checkOf(DESK, { exists: false, is_dir: false, root: "" }), isRoot: false }));
  assert.strictEqual(a.action, "create");
  assert.strictEqual(a.prefill.cwd, DESK);
  const i = oneClickPlan(deskInput({ desk: deskOf({ state: "invalid", reason: "marker unreadable" }) }));
  assert.strictEqual(i.action, "repair");
  assert.strictEqual(i.prefill.agent, "desk");
});

test("Desk on the host tier: its folder is made or repaired first, then the dialog confirms the host run", () => {
  const host = Object.assign(deskProfile(), { runtime: "host", runtime_asked: "host" });
  const a = oneClickPlan(deskInput({ profile: host, desk: deskOf({ state: "absent" }), check: null }));
  assert.strictEqual(a.action, "create");
  assert.strictEqual(a.prefill.runtime, "host");
  assert.strictEqual(oneClickPlan(deskInput({ profile: host, desk: deskOf({ state: "invalid" }) })).action, "repair");
  assert.strictEqual(oneClickPlan(deskInput({ profile: host, desk: deskOf({ state: "foreign", reason: "not ours" }) })).action, "refuse");
  const r = oneClickPlan(deskInput({ profile: host }));
  assert.strictEqual(r.action, "dialog");
  assert.match(r.reason, /host/);
  assert.deepStrictEqual(r.prefill, { agent: "desk", cwd: DESK, runtime: "host", clone: false, options: {} });
});

test("Desk on the host tier with no box layer: the dialog confirms the host run, never a refusal or a direct spawn", () => {
  const host = Object.assign(deskProfile(), { runtime: "host", runtime_asked: "host" });
  const m = Object.assign(meta(), { box_runtime: "", box_unavailable_reason: "Docker is not installed" });
  const r = oneClickPlan(deskInput({ profile: host, meta: m, boxReady: false }));
  assert.strictEqual(r.action, "dialog");
  assert.strictEqual(r.prefill.agent, "desk");
  assert.strictEqual(oneClickPlan(deskInput({ profile: host, meta: m, boxReady: false, desk: deskOf({ state: "absent" }) })).action, "create");
});

test("Desk foreign: refuse with the server's reason, verbatim", () => {
  const reason = "/home/u/culibox already exists and was not made by CuliBox. CuliBox never takes over a folder. Move it away, or choose another folder for Desk.";
  const r = oneClickPlan(deskInput({ desk: deskOf({ state: "foreign", reason }) }));
  assert.strictEqual(r.action, "refuse");
  assert.strictEqual(r.reason, reason);
  assert.strictEqual(r.prefill, undefined);
});

test("Desk state unknown or missing: the dialog, never a direct spawn", () => {
  assert.strictEqual(oneClickPlan(deskInput({ desk: null })).action, "dialog");
  assert.strictEqual(oneClickPlan(deskInput({ desk: deskOf({ state: "weird" }) })).action, "dialog");
});

test("profile missing: dialog with the toast sentence naming it", () => {
  const r = oneClickPlan(deskInput({ profile: null, profileName: "gone" }));
  assert.strictEqual(r.action, "dialog");
  assert.strictEqual(r.reason, "One-click start gone no longer exists; choose one in Settings › Projects");
  assert.strictEqual(r.prefill, undefined);
  // Without a name to say, the sentence still reads.
  assert.match(oneClickPlan(deskInput({ profile: undefined })).reason, /^One-click start .* no longer exists; choose one in Settings › Projects$/);
});

test("a missing profile is named from the Desk setting when the caller gives no name", () => {
  const r = oneClickPlan(deskInput({ profile: null, desk: deskOf({ one_click_profile: "old" }) }));
  assert.strictEqual(r.reason, "One-click start old no longer exists; choose one in Settings › Projects");
});

// UI simplify U11: on the desktop the setting is the "Desk button" row of Desk's page, so the message says so; the phone's is still at the
// top of Settings › Projects, and its words are as they were (above).
test("the message for a deleted one-click project names Desk's page on the desktop", () => {
  const said = "One-click start gone no longer exists; choose one on Desk's page in Settings › Projects";
  assert.strictEqual(oneClickPlan({ profile: null, profileName: "gone", desktop: true }).reason, said);
  assert.strictEqual(oneClickPlan({ profile: null, profileName: "gone", desktop: false }).reason, "One-click start gone no longer exists; choose one in Settings › Projects");
});

test("host tier: dialog (a host run needs the dialog's own confirmations)", () => {
  const r = oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), { runtime: "host", runtime_asked: "host" }) }));
  assert.strictEqual(r.action, "dialog");
  assert.match(r.reason, /host/);
});

test("host tier with credentials: still the dialog, never a direct start", () => {
  for (const creds of [{ tokens: ["grafana-prod"] }, { aws_connections: ["sandbox"] }, { github_owners: ["acme"] }, { tokens: ["grafana-prod"], host_guardrail: ["tokens"] }]) {
    const r = oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), { runtime: "host", runtime_asked: "host" }, creds) }));
    assert.strictEqual(r.action, "dialog", JSON.stringify(creds));
    assert.strictEqual(r.prefill.runtime, "host");
  }
});

test("host profile that would drop box settings opens on box, so it does not by itself force the dialog", () => {
  const p = Object.assign(otherProfile(), { runtime: "host", host_drops: ["context paths"] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: p })).action, "spawn");
});

test("no host tier on a machine with no box layer when the profile runs on this machine anyway: dialog", () => {
  const r = oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), { runtime_asked: "" }), meta: Object.assign(meta(), { box_runtime: "", box_unavailable_reason: "Docker is not installed" }), boxReady: false }));
  assert.strictEqual(r.action, "dialog");
});

test("box gate closed for a box profile: refuse with box_unavailable_reason and the next step", () => {
  const m = Object.assign(meta(), { box_runtime: "", box_unavailable_reason: "Docker is not installed", box_next_step: "Install Docker, then restart CuliBox." });
  const r = oneClickPlan(deskInput({ meta: m, boxReady: false }));
  assert.strictEqual(r.action, "refuse");
  assert.ok(r.reason.includes("Docker is not installed"), r.reason);
  assert.ok(r.reason.includes("Install Docker, then restart CuliBox."), r.reason);
});

test("box gate closed by the daemon: refuse with the gate's sentence", () => {
  const m = Object.assign(meta(), { box_daemon_reason: "Docker is not running", box_next_step: "Start Docker." });
  const r = oneClickPlan(deskInput({ meta: m }));
  assert.strictEqual(r.action, "refuse");
  assert.ok(r.reason.includes("Docker is not running"), r.reason);
});

test("boxReady false with a layer present: refuse, saying why when the server did", () => {
  const m = Object.assign(meta(), { box_unavailable_reason: "the VM is starting", box_next_step: "Try again in a minute." });
  const r = oneClickPlan(deskInput({ meta: m, boxReady: false }));
  assert.strictEqual(r.action, "refuse");
  assert.strictEqual(r.reason, "the VM is starting Try again in a minute.");
  const bare = oneClickPlan(deskInput({ boxReady: false }));
  assert.strictEqual(bare.action, "refuse");
  assert.ok(bare.reason.length > 0);
});

test("a git folder: dialog (private-copy dialog)", () => {
  const r = oneClickPlan(otherInput({ check: checkOf("/home/u/notes", { git_repo: "/home/u/notes" }) }));
  assert.strictEqual(r.action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf("/home/u/notes", { git_repo: "/home/u", git_inside: true }) })).action, "dialog");
});

test("a profile with clone_of: dialog", () => {
  assert.strictEqual(oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), { clone_of: "/home/u/repo" }) })).action, "dialog");
});

test("bypass warning shown: dialog", () => {
  const byMode = Object.assign(otherProfile(), { replyable: true, bypass_args: true });
  assert.strictEqual(oneClickPlan(otherInput({ profile: byMode })).action, "dialog");
  const byLegacy = Object.assign(otherProfile(), { replyable: true, legacy_bypass_key: "dangerously_skip" });
  assert.strictEqual(oneClickPlan(otherInput({ profile: byLegacy })).action, "spawn", "no bypass in the (empty) options: no warning");
  // With replies off the replies warning is gone, but the critical-rm row still shows (its own test below).
  assert.strictEqual(oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), { replyable: false, bypass_args: true }) })).action, "dialog");
});

test("a permission mode default of Bypass in the profile's option defs shows the dialog's warning: dialog", () => {
  const p = Object.assign(otherProfile(), { replyable: true, options: [{ key: "permission_mode", type: "enum", value: "bypassPermissions" }] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: p })).action, "dialog");
  const manual = Object.assign(otherProfile(), { replyable: true, options: [{ key: "permission_mode", type: "enum", value: "manual" }] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: manual })).action, "spawn");
});

test("the older bypass bool, on and with no permission_mode stored, reads as Bypass as in the dialog: dialog", () => {
  const p = Object.assign(otherProfile(), {
    replyable: true, legacy_bypass_key: "dangerously_skip",
    options: [{ key: "permission_mode", type: "enum", value: "" }, { key: "dangerously_skip", type: "bool", value: true }],
  });
  assert.strictEqual(oneClickPlan(otherInput({ profile: p })).action, "dialog");
  const off = Object.assign({}, p, { options: [{ key: "permission_mode", type: "enum", value: "" }, { key: "dangerously_skip", type: "bool", value: false }] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: off })).action, "spawn");
});

test("critical-rm row: a bypass run in place shows the strong warnbox, even with replies off: dialog", () => {
  const byArgs = Object.assign(otherProfile(), { replyable: false, bypass_args: true });
  assert.strictEqual(oneClickPlan(otherInput({ profile: byArgs })).action, "dialog");
  const byMode = Object.assign(otherProfile(), { replyable: false, options: [{ key: "permission_mode", type: "enum", value: "bypassPermissions" }] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: byMode })).action, "dialog");
  // Not in bypass: the row is dimmed ("Needs Permission mode: Bypass"), which is not a warning.
  const dimmed = Object.assign(otherProfile(), { replyable: false, options: [{ key: "permission_mode", type: "enum", value: "auto" }, { key: "skip_critical_rm_prompt", type: "bool", value: false, tier: "box" }] });
  assert.strictEqual(oneClickPlan(otherInput({ profile: dimmed })).action, "spawn");
});

test("the built-in Desk profile with its default options still spawns", () => {
  const p = Object.assign(deskProfile(), {
    options: [
      { key: "model", type: "enum", value: "" }, { key: "effort", type: "enum", value: "" },
      { key: "permission_mode", type: "enum", value: "" }, { key: "skip_critical_rm_prompt", type: "bool", value: false, tier: "box" },
    ],
  });
  assert.strictEqual(oneClickPlan(deskInput({ profile: p })).action, "spawn");
  assert.strictEqual(oneClickPlan(deskInput({ profile: Object.assign(p, { replyable: true }) })).action, "spawn");
});

test("any wsCheckLine output: dialog (a refused folder, a box refusal, a missing or non-directory path)", () => {
  const p = "/home/u/notes";
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf(p, { box: { ok: false, reason: "the folder is protected", code: "unboxable" } }) })).action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf(p, { root: "", would_add: false, refused: "it is your home" }), isRoot: true })).action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf(p, { exists: false, is_dir: false }) })).action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf(p, { is_dir: false }) })).action, "dialog");
});

test("folder not a root: dialog (the add_root disclosure)", () => {
  assert.strictEqual(oneClickPlan(otherInput({ isRoot: false })).action, "dialog");
  // Without the caller's flag, the check's own `root` field says it; a caller's true never overrides it.
  assert.strictEqual(oneClickPlan(otherInput({ isRoot: undefined, check: checkOf("/home/u/notes", { root: "" }) })).action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ isRoot: true, check: checkOf("/home/u/notes", { root: "" }) })).action, "dialog");
  assert.strictEqual(oneClickPlan(otherInput({ isRoot: undefined })).action, "spawn");
});

test("no check answer yet: dialog", () => {
  assert.strictEqual(oneClickPlan(otherInput({ check: null })).action, "dialog");
});

test("store locked: dialog (the dialog's inline unlock)", () => {
  assert.strictEqual(oneClickPlan(otherInput({ storeLocked: true })).action, "dialog");
});

test("macOS folder not shared with the VM: dialog", () => {
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf("/home/u/notes", { vm_shared: false }) })).action, "dialog");
  // null/absent means the server cannot say (not a Mac): not a reason.
  assert.strictEqual(oneClickPlan(otherInput({ check: checkOf("/home/u/notes", { vm_shared: null }) })).action, "spawn");
});

test("a non-Desk profile with no folder to start in: dialog", () => {
  const p = Object.assign(otherProfile(), { default_cwd: "" });
  assert.strictEqual(oneClickPlan(otherInput({ profile: p })).action, "dialog");
});

test("dialog rows keep the prefill so the dialog opens at the profile and folder", () => {
  const r = oneClickPlan(otherInput({ storeLocked: true }));
  assert.deepStrictEqual(r.prefill, { agent: "notes", cwd: "/home/u/notes", runtime: "box", clone: false, options: {} });
  assert.ok(r.reason, "a dialog row says why");
});

test("Desk on a machine with a locked store still opens the dialog, not a spawn", () => {
  assert.strictEqual(oneClickPlan(deskInput({ storeLocked: true })).action, "dialog");
});

test("a Desk profile in state ours with a git-looking folder is not a spawn (the dialog rule is not special-cased)", () => {
  assert.strictEqual(oneClickPlan(deskInput({ check: checkOf(DESK, { git_repo: DESK }) })).action, "dialog");
});

test("a profile that can reach more than its folder: dialog, so its reach preview is shown", () => {
  const reason = "This project has credentials or open network; check what it can reach.";
  const cases = {
    aws_inline: { aws_inline: { name: "aws", prod: false, mode: "" } },
    aws: { aws: { label: "dev" } },
    aws_connections: { aws_connections: ["dev"] },
    github_owners: { github_owners: ["acme"] },
    github: { github: { owners: [] } },
    github_permissions: { github_permissions: { contents: "read" } },
    tokens: { tokens: ["npm"] },
    secrets: { secrets: ["API_KEY"] },
    egress_open: { egress_open: true },
  };
  for (const [name, over] of Object.entries(cases)) {
    const r = oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), over) }));
    assert.strictEqual(r.action, "dialog", name);
    assert.strictEqual(r.reason, reason, name);
    assert.deepStrictEqual(r.prefill, { agent: "notes", cwd: "/home/u/notes", runtime: "box", clone: false, options: {} }, name);
  }
  // Empty lists, a false switch and nulls are no reach.
  const none = { aws_connections: [], github_owners: [], tokens: [], secrets: [], egress_open: false, aws: null, github: null, github_permissions: {} };
  assert.strictEqual(oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), none) })).action, "spawn");
  // A box refusal still wins: it is a refusal, not a dialog.
  assert.strictEqual(oneClickPlan(otherInput({ profile: Object.assign(otherProfile(), cases.tokens), boxReady: false })).action, "refuse");
});

test("garbage input never spawns", () => {
  for (const x of [undefined, null, {}, { profile: {} }, { profile: deskProfile() }]) assert.notStrictEqual(oneClickPlan(x).action, "spawn");
});

// Regression: in the browser the scripts are classic scripts in one global scope, with no require and no module. A top-level const of
// another script (PERM_MODE_KEY, BYPASS_MODE) is not a globalThis property, so it must be read by its bare name; the node tests above
// cannot see that, because require() hides it. This loads the real files, in index.html's order, into a context that has neither.
test("in a browser-like context (no require, no module) oneClickPlan runs the whole rule", () => {
  const fs = require("node:fs");
  const path = require("node:path");
  const vm = require("node:vm");
  const STATIC = path.join(__dirname, "..", "static");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const order = [...html.matchAll(/<script src="\/([^"]+\.js)"/g)].map((m) => m[1]);
  const at = (f) => order.indexOf(f);
  const files = ["tier.js", "spawnform.js", "profileview.js", "spawnpreview.js", "wspicker.js", "oneclick.js"];
  for (const f of files) assert.ok(at(f) >= 0, f + " is in index.html");
  for (const f of files.slice(0, -1)) assert.ok(at(f) < at("oneclick.js"), f + " loads before oneclick.js");
  // tierpick.js loads after tier.js (spawnRuntimeDefault reads tierPreselect when it runs), so it is in the page by any click.
  files.push("tierpick.js");
  assert.ok(at("tierpick.js") > at("tier.js"), "tierpick.js loads after tier.js");
  const ctx = vm.createContext({ repliesEnabled: true });
  assert.strictEqual(vm.runInContext("typeof require + typeof module", ctx), "undefinedundefined");
  for (const f of files.sort((a, b) => at(a) - at(b))) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  const run = (input) => vm.runInContext("oneClickPlan(" + JSON.stringify(input) + ")", ctx);

  const desk = Object.assign(deskProfile(), {
    options: [
      { key: "model", type: "enum", value: "" }, { key: "permission_mode", type: "enum", value: "" },
      { key: "skip_critical_rm_prompt", type: "bool", value: false, tier: "box" },
    ],
  });
  assert.strictEqual(run(deskInput({ profile: desk })).action, "spawn");
  const bypass = Object.assign(otherProfile(), { replyable: true, options: [{ key: "permission_mode", type: "enum", value: "bypassPermissions" }] });
  assert.strictEqual(run(otherInput({ profile: bypass })).action, "dialog");
  const legacy = Object.assign(otherProfile(), {
    replyable: true, legacy_bypass_key: "dangerously_skip",
    options: [{ key: "permission_mode", type: "enum", value: "" }, { key: "dangerously_skip", type: "bool", value: true }],
  });
  assert.strictEqual(run(otherInput({ profile: legacy })).action, "dialog");
  const bound = Object.assign(otherProfile(), { tokens: ["npm"] });
  assert.strictEqual(run(otherInput({ profile: bound })).action, "dialog");
});
