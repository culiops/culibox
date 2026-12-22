"use strict";
const test = require("node:test");
const assert = require("node:assert");
const f = require("../static/spawnform.js");
// Fixtures are local to this file: the profile, its Permission mode enum and the accounts the carry rules read.
const CARRY_MODE = { key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"] };
const CARRY_MODEL = { key: "model", label: "Model", type: "enum", choices: ["fable", "opus", "sonnet", "haiku"] };
const CARRY_EFFORT = { key: "effort", label: "Effort", type: "enum", choices: ["low", "medium", "high", "xhigh", "max"] };
const CARRY_CRIT = { key: "skip_critical_rm_prompt", label: "Skip the critical-rm prompt", type: "bool", tier: "box" };
const carryProf = (mode, over) => Object.assign({ name: "p", claude: true, options: [CARRY_MODEL, CARRY_EFFORT, Object.assign({}, CARRY_MODE, { value: mode }), CARRY_CRIT] }, over);
// The default account's tick is on here (an existing install; GET /api/accounts sends inherit_personal on its row when it is on).
const CARRY_ACCTS = [{ name: "default", default: true, inherit_personal: true }, { name: "work" }, { name: "mine", inherit_personal: true }];

test("spawnChoicesRead: anything but the v1 shape is an empty store", () => {
  for (const raw of [null, "", "{", "[]", '{"v":2,"profiles":{}}', '{"v":1,"profiles":[]}']) assert.deepStrictEqual(f.spawnChoicesRead(raw), { v: 1, profiles: {} }, String(raw));
  const s = f.spawnChoicesRead('{"v":1,"profiles":{"p":{"t":5,"options":{"model":"opus","x":{"a":1}},"account":"work"},"q":7}}');
  assert.deepStrictEqual(s.profiles, { p: { t: 5, options: { model: "opus" }, account: "work" } });
});

test("spawnChoicesRead: an entry with a bad time, options or account is dropped", () => {
  const s = f.spawnChoicesRead(JSON.stringify({ v: 1, profiles: {
    ok: { t: 1, options: { a: true, b: "x", c: 3, d: null }, account: "" },
    noTime: { t: "1", options: {}, account: "" },
    noOpts: { t: 1, options: [], account: "" },
    noAcct: { t: 1, options: {} },
  } }));
  assert.deepStrictEqual(s, { v: 1, profiles: { ok: { t: 1, options: { a: true, b: "x" }, account: "" } } });
});

test("spawnChoicesRecord: newest per profile, at most 20 profiles, oldest dropped", () => {
  let s = f.spawnChoicesRead(null);
  for (let i = 0; i < 21; i++) s = f.spawnChoicesRecord(s, "p" + i, { model: "opus" }, "", 1000 + i);
  assert.strictEqual(Object.keys(s.profiles).length, 20);
  assert.ok(!("p0" in s.profiles));
  s = f.spawnChoicesRecord(s, "p5", { effort: "high" }, "work", 5000);
  assert.deepStrictEqual(s.profiles.p5, { t: 5000, options: { effort: "high" }, account: "work" });
});

test("spawnChoicesRecord: returns a new store, keeps only bool and string option values", () => {
  const before = f.spawnChoicesRead(null);
  const after = f.spawnChoicesRecord(before, "p", { model: "opus", n: 3, o: { a: 1 }, b: false, z: null }, "work", 7);
  assert.deepStrictEqual(before, { v: 1, profiles: {} });
  assert.deepStrictEqual(after.profiles.p.options, { model: "opus", b: false });
});

test("spawnCarryPlan: model and effort carry when the profile still offers them", () => {
  const r = f.spawnCarryPlan({ options: { model: "opus", effort: "high" } }, carryProf("manual"), CARRY_ACCTS);
  assert.deepStrictEqual(r.options, { model: "opus", effort: "high" });
  assert.deepStrictEqual(r.dropped, []);
});

test("spawnCarryPlan: a value the profile no longer offers is dropped, silently", () => {
  const r = f.spawnCarryPlan({ options: { model: "gpt-x", effort: "" } }, carryProf("manual"), CARRY_ACCTS);
  assert.deepStrictEqual(r.options, {});
  assert.deepStrictEqual(r.dropped, []);
  const gone = f.spawnCarryPlan({ options: { model: "opus" } }, carryProf("manual", { options: [CARRY_EFFORT] }), CARRY_ACCTS);
  assert.deepStrictEqual(gone.options, {});
  assert.deepStrictEqual(gone.dropped, []);
});

// The Model option allows a typed id (allowCustom on a profile's option): a remembered id that is not a listed choice is kept when it fits
// the id pattern, and dropped, silently as any value the profile no longer offers, when it does not. An option without allowCustom keeps the
// strict rule (the test above).
test("spawnCarryPlan: with allowCustom a remembered id that fits the pattern is kept, one that does not is dropped", () => {
  const open = (extra) => carryProf("manual", { options: [Object.assign({}, CARRY_MODEL, { allowCustom: true }), CARRY_EFFORT, ...(extra || [])] });
  const kept = f.spawnCarryPlan({ options: { model: "claude-opus-5-6" } }, open(), CARRY_ACCTS);
  assert.deepStrictEqual(kept.options, { model: "claude-opus-5-6" });
  assert.deepStrictEqual(kept.dropped, []);
  for (const bad of ["gpt-x!", "Claude-Opus", "-p", "", " opus", "x".repeat(65)]) {
    const r = f.spawnCarryPlan({ options: { model: bad } }, open(), CARRY_ACCTS);
    assert.deepStrictEqual(r.options, {}, JSON.stringify(bad));
    assert.deepStrictEqual(r.dropped, []);
  }
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { model: "opus" } }, open(), CARRY_ACCTS).options, { model: "opus" }, "a listed choice still goes");
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { model: "claude-opus-5-6" } }, carryProf("manual"), CARRY_ACCTS).options, {}, "no allowCustom: dropped as before");
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { effort: "ultra" } }, open(), CARRY_ACCTS).options, {}, "effort does not allow a typed value");
});

test("optCustomOK: the model id pattern, exactly", () => {
  for (const ok of ["opus", "claude-opus-5-6", "claude-opus-5-6[1m]", "claude-haiku-4-5-20251001", "a", "0x", "x".repeat(64)]) assert.strictEqual(f.optCustomOK(ok), true, ok);
  for (const bad of ["", "Opus", "-opus", ".opus", "[1m]", "claude opus", "claude_opus", "x".repeat(65), "opus\n", "opus!", 5, null, undefined]) assert.strictEqual(f.optCustomOK(bad), false, String(bad));
});

test("spawnCarryPlan: a key that is not a carry key is not carried, and nothing is said", () => {
  const other = { key: "theme", label: "Theme", type: "enum", choices: ["dark", "light"] };
  const r = f.spawnCarryPlan({ options: { theme: "dark" } }, carryProf("manual", { options: [other] }), CARRY_ACCTS);
  assert.deepStrictEqual(r.options, {});
  assert.deepStrictEqual(r.dropped, []);
});

test("spawnCarryPlan: a wider mode resets to the profile default and is named in the note", () => {
  const r = f.spawnCarryPlan({ options: { permission_mode: "bypassPermissions" } }, carryProf("manual"), CARRY_ACCTS);
  assert.ok(!("permission_mode" in r.options));
  assert.deepStrictEqual(r.dropped, [{ label: "Permission mode", value: "Bypass" }]);
  assert.strictEqual(f.spawnCarryNote(r.dropped), "Not carried over from your last start: Permission mode Bypass. Choose again if this session needs it.");
});

test("spawnCarryPlan: a narrower or equal mode carries; acceptEdits over a Manual default does not", () => {
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { permission_mode: "plan" } }, carryProf("auto"), CARRY_ACCTS).options, { permission_mode: "plan" });
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { permission_mode: "acceptEdits" } }, carryProf("manual"), CARRY_ACCTS).dropped, [{ label: "Permission mode", value: "Accept edits" }]);
});

test("spawnCarryPlan: a mode equal to the default, empty, or not offered says nothing", () => {
  for (const last of ["manual", "", "dontAsk"]) {
    const r = f.spawnCarryPlan({ options: { permission_mode: last } }, carryProf("manual"), CARRY_ACCTS);
    assert.deepStrictEqual(r, { options: {}, account: undefined, dropped: [] }, last);
  }
});

test("spawnCarryPlan: the default mode comes from the legacy bypass bool when the enum is empty", () => {
  const legacy = { key: "dangerously", label: "Skip permissions", type: "bool", value: true };
  const p = carryProf("", { legacy_bypass_key: "dangerously", options: [Object.assign({}, CARRY_MODE, { value: "" }), legacy] });
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { permission_mode: "auto" } }, p, CARRY_ACCTS).options, { permission_mode: "auto" });
  const off = Object.assign({}, p, { options: [Object.assign({}, CARRY_MODE, { value: "" }), Object.assign({}, legacy, { value: false })] });
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { permission_mode: "auto" } }, off, CARRY_ACCTS).dropped, [{ label: "Permission mode", value: "Auto" }]);
});

test("permModeWidens: an unknown choice on either side fails closed", () => {
  assert.strictEqual(f.permModeWidens("dontAsk", "manual"), true);
  assert.strictEqual(f.permModeWidens("plan", "custom"), true);
  assert.strictEqual(f.permModeWidens("manual", ""), false);
  assert.strictEqual(f.permModeWidens("acceptEdits", ""), true);
  assert.strictEqual(f.permModeWidens("plan", "manual"), false);
  assert.strictEqual(f.permModeWidens("toString", "manual"), true);
});

test("spawnCarryPlan: a bool turned on last time is never carried and is named", () => {
  const r = f.spawnCarryPlan({ options: { skip_critical_rm_prompt: true } }, carryProf("bypassPermissions"), CARRY_ACCTS);
  assert.deepStrictEqual(r.options, {});
  assert.deepStrictEqual(r.dropped, [{ label: "Skip the critical-rm prompt", value: "on" }]);
});

test("spawnCarryPlan: a bool the profile already has on, or that was off, says nothing", () => {
  const on = carryProf("manual", { options: [Object.assign({}, CARRY_CRIT, { value: true })] });
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { skip_critical_rm_prompt: true } }, on, CARRY_ACCTS).dropped, []);
  assert.deepStrictEqual(f.spawnCarryPlan({ options: { skip_critical_rm_prompt: false } }, carryProf("manual"), CARRY_ACCTS).dropped, []);
});

test("spawnCarryPlan: an account carries unless it brings the personal config the profile's own does not", () => {
  assert.strictEqual(f.spawnCarryPlan({ account: "work" }, carryProf("manual", { account: "mine" }), CARRY_ACCTS).account, "work");
  const wide = f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "work" }), CARRY_ACCTS);
  assert.strictEqual(wide.account, undefined);
  assert.deepStrictEqual(wide.dropped, [{ label: "Agent account", value: "default" }]);
  assert.strictEqual(f.spawnCarryPlan({ account: "gone" }, carryProf("manual"), CARRY_ACCTS).account, undefined);
  assert.strictEqual(f.spawnCarryPlan({ account: "work" }, carryProf("manual", { claude: false }), CARRY_ACCTS).account, undefined);
});

test("spawnCarryPlan: an inherit_personal account over a plain-account profile is reset and named", () => {
  const r = f.spawnCarryPlan({ account: "mine" }, carryProf("manual", { account: "work" }), CARRY_ACCTS);
  assert.strictEqual(r.account, undefined);
  assert.deepStrictEqual(r.dropped, [{ label: "Agent account", value: "mine" }]);
});

test("spawnCarryPlan: an account carries when the profile's own already brings the personal config, or is the same", () => {
  assert.strictEqual(f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "mine" }), CARRY_ACCTS).account, "default");
  assert.strictEqual(f.spawnCarryPlan({ account: "mine" }, carryProf("manual"), CARRY_ACCTS).account, "mine");
  const same = f.spawnCarryPlan({ account: "work" }, carryProf("manual", { account: "work" }), CARRY_ACCTS);
  assert.deepStrictEqual(same, { options: {}, account: undefined, dropped: [] });
  assert.strictEqual(f.spawnCarryPlan({ account: "" }, carryProf("manual"), CARRY_ACCTS).account, undefined);
});

// Library slice 2 Part B (R19): the default account follows its own tick, as session.go does; a fresh install's default is off.
test("acctBringsPersonal: the default account brings the personal config only when its tick is on", () => {
  assert.strictEqual(f.acctBringsPersonal("default", CARRY_ACCTS), true);
  const off = [{ name: "default", default: true }, { name: "work" }, { name: "mine", inherit_personal: true }];
  assert.strictEqual(f.acctBringsPersonal("default", off), false, "no inherit_personal on the default row: off");
  assert.strictEqual(f.acctBringsPersonal("default", []), true, "a list without it (empty, not loaded yet): assumed to bring it, as importsAccountInherits does");
  assert.strictEqual(f.acctBringsPersonal("mine", off), true);
  // Unticked, the default no longer widens over a plain pin, and a personal account widens over an unpinned project.
  assert.strictEqual(f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "work" }), off).account, "default");
  const wide = f.spawnCarryPlan({ account: "mine" }, carryProf("manual"), off);
  assert.strictEqual(wide.account, undefined);
  assert.deepStrictEqual(wide.dropped, [{ label: "Agent account", value: "mine" }]);
});

// B5b fix round 1 (Minor 4): with the accounts list empty or not loaded, the carry plan fails closed: the account a start would switch to is
// taken to bring the personal config (importsAccountInherits' side), a pin the list lacks is taken not to, so a widening is never missed.
test("acctWidens fails closed on an unknown list: default over a pin is dropped with [] as with a ticked default", () => {
  assert.strictEqual(f.acctBringsPersonal("ghost", []), true);
  const wide = f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "work" }), []);
  assert.strictEqual(wide.account, undefined);
  assert.deepStrictEqual(wide.dropped, [{ label: "Agent account", value: "default" }]);
  // A pin the list lacks never counts as bringing it: a ticked account over it widens.
  const r = f.spawnCarryPlan({ account: "mine" }, carryProf("manual", { account: "gone" }), CARRY_ACCTS);
  assert.deepStrictEqual(r.dropped, [{ label: "Agent account", value: "mine" }]);
  // spawnTouchedPlan follows the same rule.
  const prof = { name: "x", claude: true, account: "claude-box", options: [] };
  const t = f.spawnTouchedPlan({}, "default", prof, []);
  assert.strictEqual(t.account, undefined);
  assert.deepStrictEqual(t.dropped.map((d) => d.value), ["default"]);
  // The known cases are unchanged: an unticked default carries over a plain pin, a ticked one does not.
  const off = [{ name: "default", default: true }, { name: "work" }];
  assert.strictEqual(f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "work" }), off).account, "default");
  assert.strictEqual(f.spawnCarryPlan({ account: "default" }, carryProf("manual", { account: "work" }), CARRY_ACCTS).account, undefined);
});

test("spawnCarryNote: empty for nothing, one line naming everything otherwise", () => {
  assert.strictEqual(f.spawnCarryNote([]), "");
  assert.strictEqual(
    f.spawnCarryNote([{ label: "Permission mode", value: "Bypass" }, { label: "Agent account", value: "default" }]),
    "Not carried over from your last start: Permission mode Bypass, Agent account default. Choose again if this session needs it.");
});

// C4 (#414): spawnTouchedPlan applies spawnCarryPlan's widening rule to the values touched in New session when the project Start runs
// changes; unlike a remembered choice, a touched value of any option key is kept unless it widens.
test("spawnTouchedPlan: drops a wider mode, a bool turned on and a personal account over a token pin; keeps the rest", () => {
  const MODE = { key: "permission_mode", label: "Permission mode", type: "enum", choices: ["plan", "manual", "acceptEdits", "bypassPermissions"], value: "acceptEdits" };
  const SKIP = { key: "skip_critical_rm_prompt", label: "Skip prompt", type: "bool", value: false };
  const prof = { name: "x", claude: true, account: "claude-box", options: [MODE, SKIP, { key: "effort", type: "enum", choices: ["low", "high"], value: "low" }] };
  const accts = [{ name: "default", default: true, inherit_personal: true }, { name: "claude-box" }, { name: "work", inherit_personal: true }, { name: "ci" }];
  const p = f.spawnTouchedPlan({ permission_mode: "bypassPermissions", skip_critical_rm_prompt: true, effort: "high" }, "default", prof, accts);
  assert.deepStrictEqual(p.options, { effort: "high" });
  assert.strictEqual(p.account, undefined);
  assert.deepStrictEqual(p.dropped.map((d) => d.label + " " + d.value), ["Permission mode Bypass", "Skip prompt on", "Agent account default"]);
  assert.strictEqual(f.spawnTouchedNote("x", p.dropped), "Not kept for x: Permission mode Bypass, Skip prompt on, Agent account default. Its own setting is stricter; choose again if this session needs it.");
  // Equal or stricter is kept; a bool turned off is kept; an account that brings nothing personal is kept.
  const q = f.spawnTouchedPlan({ permission_mode: "plan", skip_critical_rm_prompt: false }, "ci", prof, accts);
  assert.deepStrictEqual([q.options, q.account, q.dropped], [{ permission_mode: "plan", skip_critical_rm_prompt: false }, "ci", []]);
  assert.strictEqual(f.spawnTouchedPlan({}, "work", prof, accts).account, undefined, "inherit_personal brings the personal config too");
  assert.strictEqual(f.spawnTouchedPlan({}, "work", { ...prof, account: "" }, accts).account, "work", "over an unpinned project (default) nothing widens");
  // A project whose legacy bypass bool is on ranks as Bypass: a touched Bypass is not wider there.
  const legacy = { name: "l", claude: true, legacy_bypass_key: "dangerously_skip", options: [{ ...MODE, value: "" }, { key: "dangerously_skip", type: "bool", value: true }] };
  assert.deepStrictEqual(f.spawnTouchedPlan({ permission_mode: "bypassPermissions" }, undefined, legacy, accts).dropped, []);
  assert.strictEqual(f.spawnTouchedNote("x", []), "");
});
