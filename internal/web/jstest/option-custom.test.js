"use strict";
// The Model option's "Other..." (the plan 2026-12-22, Task 2): an option with allowCustom (/api/profiles) or allow_custom
// (/api/options) is drawn as a select whose last entry is "Other...", plus a text field for the id, wherever it is drawn. This file
// covers the New session form (renderOptions) and the older profile editor (renderPfOptions); the project page is in
// profilepage.test.js and the remembered choices in spawncarry.test.js. app.js is not exported: the functions are cut out of it and
// run on the fake DOM beside the real spawnform.js and profileform.js, as permmode-dialog.test.js does.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, EvNode } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const APP = fs.readFileSync(path.join(STATIC, "app.js"), "utf8");
function appFn(name) {
  const at = APP.indexOf("function " + name + "(");
  assert.ok(at >= 0, name + " is in app.js");
  return APP.slice(at, APP.indexOf("\n}\n", at) + 2);
}

const MODEL = { key: "model", label: "Model", type: "enum", choices: ["fable", "opus", "sonnet", "haiku"], value: "", allowCustom: true };
const EFFORT = { key: "effort", label: "Effort", type: "enum", choices: ["low", "medium", "high", "xhigh", "max"], value: "" };
const PLAIN = { key: "mode", label: "Mode", type: "enum", choices: ["a", "b", "c"], value: "b" };
const WIDE = { key: "wide", label: "Wide", type: "enum", choices: ["a", "b", "c", "d", "e", "f"], value: "c" };
const HINT = "An exact version needs a Claude Code new enough to know it.";

// The New session form with `profile`; desktop: where Model sits beside Effort.
function formPage(profile, desktop) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const els = {};
  for (const id of ["spawn", "options", "effort-slot", "effort-row", "spawn-adv"]) els[id] = new Node("div", doc);
  els.spawn.append(els["effort-slot"], els.options);
  const box = {
    document: doc, console, gateRuns: 0,
    $: (id) => els[id] || null,
    drawerDesktop: () => desktop,
    currentProfile: () => profile,
    spawnWhere: () => ({ runtime: "box", clone: true }),
    syncSpawnGate() { box.gateRuns++; },
    syncSpawnExtras() {},
    syncCritRmRow() {},
  };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["spawnform.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  new vm.Script(["buildSeg", "isEffortOptionKey", "renderOptions", "getOptions", "optCtrlValue", "optCustomBlock"].map(appFn).join("\n"), { filename: "app.js" }).runInContext(ctx);
  const run = (code) => new vm.Script(code).runInContext(ctx);
  return { box, els, run, ctx, at: (sel) => els.spawn.querySelector(sel), doc };
}
const prof = (...options) => ({ name: "claude", claude: true, options });
const optionTexts = (sel) => sel.children.map((o) => o.textContent);
const shown = (n) => n.hidden !== true;

test("an option with allowCustom is a select ending in Other..., never a segmented control, at any choice count", () => {
  for (const desktop of [true, false]) {
    for (const choices of [["a"], ["a", "b"], ["a", "b", "c", "d"], ["a", "b", "c", "d", "e"], ["a", "b", "c", "d", "e", "f", "g"]]) {
      const t = formPage(prof(Object.assign({}, MODEL, { choices })), desktop);
      t.run("renderOptions()");
      const ctrl = t.at('[data-key="model"]');
      assert.strictEqual(ctrl.tag, "select", choices.length + " choices, desktop " + desktop);
      assert.ok(!ctrl.classList.contains("seg"));
      const texts = optionTexts(ctrl);
      assert.strictEqual(texts[texts.length - 1], "Other...");
      assert.deepStrictEqual(texts.filter((x) => x !== "Other..." && x !== "(agent default)"), choices);
    }
  }
});

test("the text field is labelled Model id, hidden until Other... is picked, and carries the hint then", () => {
  const t = formPage(prof(MODEL), true);
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  const wrap = sel.parent.querySelector(".opt-custom");
  assert.ok(wrap, "the control sits in the option's row");
  assert.strictEqual(wrap.hidden, true, "hidden while a listed choice (or none) is picked");
  assert.strictEqual(wrap.querySelector("label").textContent, "Model id");
  assert.strictEqual(wrap.querySelector(".opt-custom-hint").textContent, HINT);
  sel.value = "__other__";
  sel.onchange();
  assert.strictEqual(wrap.hidden, false);
  assert.strictEqual(sel.dataset.touched, "1", "a pick is this run's own choice (spawnSyncValues keeps it)");
  sel.value = "opus";
  sel.onchange();
  assert.strictEqual(wrap.hidden, true);
});

test("a typed id is what optCtrlValue gives; an id that does not fit gives nothing and marks the field", () => {
  const t = formPage(prof(MODEL), true);
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  const field = sel.parent.querySelector("input");
  sel.value = "__other__";
  sel.onchange();
  const type = (v) => { field.value = v; field.oninput(); };
  type("claude-opus-5-6");
  assert.strictEqual(t.run("optCtrlValue")(sel), "claude-opus-5-6");
  assert.strictEqual(t.run("getOptions()").model, "claude-opus-5-6");
  assert.strictEqual(field.getAttribute("aria-invalid"), null);
  assert.ok(!field.classList.contains("is-bad"));
  type("Claude Opus");
  assert.strictEqual(t.run("optCtrlValue")(sel), "", "no value");
  assert.strictEqual(t.run("getOptions()").model, "");
  assert.strictEqual(field.getAttribute("aria-invalid"), "true");
  assert.ok(field.classList.contains("is-bad"));
  type("  opus-5  ");
  assert.strictEqual(t.run("optCtrlValue")(sel), "opus-5", "surrounding spaces are not part of the id");
  sel.value = "sonnet";
  sel.onchange();
  assert.strictEqual(t.run("optCtrlValue")(sel), "sonnet", "a listed pick wins over what is left in the hidden field");
});

test("Start is blocked (optCustomBlock) while the field is shown and empty or invalid, and each typed change asks the gate again", () => {
  const t = formPage(prof(MODEL), true);
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  const field = sel.parent.querySelector("input");
  assert.strictEqual(t.run("optCustomBlock()"), "", "a listed choice");
  sel.value = "__other__";
  sel.onchange();
  assert.match(t.run("optCustomBlock()"), /Type a model id/);
  field.value = "Claude Opus";
  const before = t.box.gateRuns;
  field.oninput();
  assert.ok(t.box.gateRuns > before, "typing re-checks the gate");
  assert.match(t.run("optCustomBlock()"), /not a valid model id/);
  field.value = "claude-opus-5-6";
  field.oninput();
  assert.strictEqual(t.run("optCustomBlock()"), "");
  field.value = "Bad Id";
  field.oninput();
  sel.value = "opus";
  sel.onchange();
  assert.strictEqual(t.run("optCustomBlock()"), "", "the field is hidden: its text does not count");
});

test("a stored value that is not a choice opens as Other... with the field filled, an invalid one too", () => {
  for (const [stored, invalid] of [["claude-opus-5-6", false], ["Claude Opus 5.6", true]]) {
    const t = formPage(prof(Object.assign({}, MODEL, { value: stored })), true);
    t.run("renderOptions()");
    const sel = t.at('[data-key="model"]');
    assert.strictEqual(sel.value, "__other__", stored);
    const field = sel.parent.querySelector("input");
    assert.strictEqual(field.value, stored);
    assert.strictEqual(sel.parent.querySelector(".opt-custom").hidden, false);
    assert.strictEqual(field.classList.contains("is-bad"), invalid);
    assert.strictEqual(optionTexts(sel).includes("(agent default)"), false, "a value is set: no blank entry, as before");
  }
  const t = formPage(prof(Object.assign({}, MODEL, { value: "opus" })), true);
  t.run("renderOptions()");
  assert.strictEqual(t.at('[data-key="model"]').value, "opus", "a choice stays a choice");
});

test("optCustomSet puts a remembered, duplicated or kept value on the control: a listed one on its entry, any other in the field", () => {
  const t = formPage(prof(MODEL), true);
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  t.run("optCustomSet")(sel, "claude-opus-5-6");
  assert.strictEqual(sel.value, "__other__");
  assert.strictEqual(sel.parent.querySelector("input").value, "claude-opus-5-6");
  assert.strictEqual(sel.parent.querySelector(".opt-custom").hidden, false);
  assert.strictEqual(t.run("optCtrlValue")(sel), "claude-opus-5-6");
  t.run("optCustomSet")(sel, "haiku");
  assert.strictEqual(sel.value, "haiku");
  assert.strictEqual(sel.parent.querySelector(".opt-custom").hidden, true);
  assert.strictEqual(t.run("optCtrlValue")(sel), "haiku");
});

test("an option without allowCustom is drawn as it was: a seg up to five choices (a select on the desktop for Model), a select beyond", () => {
  const t = formPage(prof(PLAIN, EFFORT, WIDE, Object.assign({}, MODEL, { allowCustom: undefined })), false);
  t.run("renderOptions()");
  const mode = t.at('[data-key="mode"]');
  assert.ok(mode.classList.contains("seg"));
  assert.deepStrictEqual(mode.children.map((b) => b.textContent), ["a", "b", "c"]);
  assert.strictEqual(mode.dataset.value, "b");
  assert.ok(t.at('[data-key="effort"]').classList.contains("seg"));
  const wide = t.at('[data-key="wide"]');
  assert.strictEqual(wide.tag, "select");
  assert.deepStrictEqual(optionTexts(wide), ["a", "b", "c", "d", "e", "f"]);
  assert.strictEqual(wide.parent.querySelector(".opt-custom"), null, "no text field");
  assert.ok(t.at('[data-key="model"]').classList.contains("seg"), "a phone draws a 4-choice Model as a seg without allowCustom");
  assert.strictEqual(t.run("optCustomBlock()"), "");
  const d = formPage(prof(Object.assign({}, MODEL, { allowCustom: false })), true);
  d.run("renderOptions()");
  const sel = d.at('[data-key="model"]');
  assert.deepStrictEqual(optionTexts(sel), ["(agent default)", "fable", "opus", "sonnet", "haiku"]);
  assert.strictEqual(sel.parent.querySelector(".opt-custom"), null);
});

// --- the older profile editor (renderPfOptions); its defs come from /api/options, where the field is allow_custom --------------

function editorPage(defs, extra) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const els = { "pf-bin": new Node("input", doc), "pf-options": new Node("div", doc) };
  els["pf-bin"].value = "claude";
  const box = Object.assign({ document: doc, console, $: (id) => els[id] || null, optionDefs: defs }, extra || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["spawnform.js", "profileform.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  new vm.Script(["buildSeg", "optApplies", "renderPfOptions", "optCustomBlock"].map(appFn).join("\n"), { filename: "app.js" }).runInContext(ctx);
  return { box, els, run: (code) => new vm.Script(code).runInContext(ctx), at: (sel) => els["pf-options"].querySelector(sel), ctx };
}
const DEFS = [{ key: "model", label: "Model", type: "enum", choices: ["fable", "opus", "sonnet", "haiku"], allow_custom: true, bins: ["claude"] }];

test("the profile editor draws Model with allow_custom as a select ending in Other..., not a seg, and not set stays first", () => {
  const t = editorPage(DEFS);
  t.run("renderPfOptions({})");
  const sel = t.at('[data-optkey="model"]');
  assert.strictEqual(sel.tag, "select");
  assert.deepStrictEqual(optionTexts(sel), ["(not set)", "fable", "opus", "sonnet", "haiku", "Other..."]);
  assert.strictEqual(sel.value, "");
  assert.strictEqual(sel.parent.querySelector(".opt-custom").hidden, true);
  assert.strictEqual(sel.parent.querySelector("label.flab").textContent, "Model");
});

test("the profile editor opens a stored id that is not a choice on Other... with the field filled (it fell to (not set) before)", () => {
  const t = editorPage(DEFS);
  t.run('renderPfOptions({ model: "claude-opus-5-6" })');
  const sel = t.at('[data-optkey="model"]');
  assert.strictEqual(sel.value, "__other__");
  assert.strictEqual(sel.parent.querySelector("input").value, "claude-opus-5-6");
  assert.strictEqual(t.run("optCustomText")(sel), "claude-opus-5-6", "what Save reads");
  t.run('renderPfOptions({ model: "Claude Opus 5.6" })');
  const bad = t.at('[data-optkey="model"]');
  assert.strictEqual(t.run("optCustomText")(bad), "Claude Opus 5.6", "an invalid id is still what Save sends, so the server refuses it in words");
  assert.ok(bad.parent.querySelector("input").classList.contains("is-bad"));
});

test("the editor's Save reads the Model control through optCustomText", () => {
  const m = /function readForm\(\) \{[\s\S]*?\n\}\n/.exec(APP);
  assert.ok(m, "readForm is in app.js");
  assert.match(m[0], /optCustomText\(ctrl\)/);
});

test("the profile editor draws an option without allow_custom as before: a seg for up to three choices, (not set) and the choices otherwise", () => {
  const t = editorPage([
    { key: "mode", label: "Mode", type: "enum", choices: ["a", "b"], bins: ["claude"] },
    { key: "model", label: "Model", type: "enum", choices: ["fable", "opus", "sonnet", "haiku"], bins: ["claude"] },
  ]);
  t.run('renderPfOptions({ model: "opus" })');
  assert.ok(t.at('[data-optkey="mode"]').classList.contains("seg"));
  const sel = t.at('[data-optkey="model"]');
  assert.deepStrictEqual(optionTexts(sel), ["(not set)", "fable", "opus", "sonnet", "haiku"]);
  assert.strictEqual(sel.parent.querySelector(".opt-custom"), null);
});

// --- Start waits: syncSpawnGate (spawnpanel.js) reads optCustomBlock -----------------------------------------------------------

test("syncSpawnGate blocks Start with optCustomBlock's reason, with no daemon re-read (noLayer), and lets it go when the reason goes", () => {
  const SP = fs.readFileSync(path.join(STATIC, "spawnpanel.js"), "utf8");
  const at = SP.indexOf("function syncSpawnGate(");
  assert.ok(at >= 0);
  const src = SP.slice(at, SP.indexOf("\n}\n", at) + 2);
  const go = new Node("button");
  const form = new Node("div");
  form.append(go);
  go.attrs.type = "submit";
  let reason = "";
  const calls = [];
  const box = {
    spawnPanelOn: () => true, spawnBoxGate: () => ({ blocked: false, show: false }), spawnPhoneGate: (g) => g, spawnGateInput: () => ({}),
    $: (id) => (id === "spawn" ? form : null), spawnBusy: false, spawnGateErr: "",
    setDisabledReason: (el, blocked, text) => calls.push([blocked, text]),
    optCustomBlock: () => reason,
  };
  const ctx = vm.createContext(box);
  new vm.Script(src + "\nthis.syncSpawnGate = syncSpawnGate;").runInContext(ctx);
  assert.strictEqual(box.syncSpawnGate().blocked, false);
  reason = "Type a model id, or pick one from the list.";
  const g = box.syncSpawnGate();
  assert.strictEqual(g.blocked, true);
  assert.strictEqual(g.noLayer, true);
  assert.deepStrictEqual(calls[calls.length - 1], [true, reason]);
  reason = "";
  assert.strictEqual(box.syncSpawnGate().blocked, false);
  assert.strictEqual(calls[calls.length - 1][0], false);
});


// --- Fix round 1: the reason is on the line under the field; an empty or invalid id holds Save in every place ---------------------

const EMPTY_LINE = "Type a model id, or pick one from the list.";
const BAD_LINE = "That is not a valid model id: use lowercase letters, digits, dots, dashes and square brackets.";

test("the line under the field says why while it is empty or invalid, and is the hint when the id is valid (the shared control)", () => {
  const t = formPage(prof(Object.assign({}, MODEL, { value: "opus" })), true);
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  const field = sel.parent.querySelector("input");
  const line = () => sel.parent.querySelector(".opt-custom-hint");
  assert.strictEqual(line().textContent, HINT, "a listed choice: the hint (hidden with the field)");
  sel.value = "__other__";
  sel.onchange();
  assert.strictEqual(line().textContent, EMPTY_LINE, "Other... with an empty field");
  assert.ok(line().classList.contains("is-bad"));
  field.value = "Claude Opus";
  field.oninput();
  assert.strictEqual(line().textContent, BAD_LINE);
  assert.ok(line().classList.contains("is-bad"));
  field.value = "claude-opus-5-6";
  field.oninput();
  assert.strictEqual(line().textContent, HINT);
  assert.ok(!line().classList.contains("is-bad"));
  assert.strictEqual(field.getAttribute("aria-describedby"), line().id, "the field points at the line");
  // A stored invalid id opens with the reason already on the line.
  const b = formPage(prof(Object.assign({}, MODEL, { value: "Claude Opus 5.6" })), true);
  b.run("renderOptions()");
  assert.strictEqual(b.at('[data-key="model"]').parent.querySelector(".opt-custom-hint").textContent, BAD_LINE);
});

// saveProfile (app.js), cut out and run with stand-ins for what follows its first checks: the typed-id check comes before any other
// and a held Save sends nothing. A valid id gets past it (the stand-in readForm has no name, so the next check answers).
function savePage(defs, stored) {
  const calls = { errors: [], sent: 0 };
  const els = { "pf-runtime": new Node("div"), "pf-stale": new Node("div") };
  const t = editorPage(defs, {
    readForm: () => ({ name: "", bin: "claude", options: {} }), pfKeepAsk: () => null, segValue: () => "box",
    setDialogError: (id, m) => { if (m) calls.errors.push(m); }, pfMovedNote() {}, pfSaveError: (m) => calls.errors.push(m),
    pfMovedLine: () => "", pfBoxReasons: () => [], keepMerge: (p) => p, cdSendProfile: async () => { calls.sent++; return {}; },
  });
  Object.assign(t.els, els);
  const at = APP.indexOf("async function saveProfile(");
  assert.ok(at >= 0);
  new vm.Script(APP.slice(at, APP.indexOf("\n}\n", at) + 2), { filename: "app.js:saveProfile" }).runInContext(t.ctx);
  t.run("renderPfOptions(" + JSON.stringify(stored) + ")");
  return Object.assign(t, { calls });
}

test("the profile editor holds Save while Other... is picked with an empty or invalid id: nothing is sent, the reason is the error line", async () => {
  const t = savePage(DEFS, { model: "opus" });
  const sel = t.at('[data-optkey="model"]');
  assert.strictEqual(sel.value, "opus");
  sel.value = "__other__";
  sel.onchange();
  const line = () => sel.parent.querySelector(".opt-custom-hint").textContent;
  assert.strictEqual(line(), EMPTY_LINE, "the reason is under the field");
  await t.run("saveProfile()");
  assert.deepStrictEqual(t.calls.errors, [EMPTY_LINE]);
  assert.strictEqual(t.calls.sent, 0);
  const field = sel.parent.querySelector("input");
  field.value = "Claude Opus";
  field.oninput();
  assert.strictEqual(line(), BAD_LINE);
  await t.run("saveProfile()");
  assert.strictEqual(t.calls.errors[t.calls.errors.length - 1], BAD_LINE);
  assert.strictEqual(t.calls.sent, 0);
  field.value = "claude-opus-5-6";
  field.oninput();
  assert.strictEqual(line(), HINT);
  await t.run("saveProfile()");
  assert.strictEqual(t.calls.errors[t.calls.errors.length - 1], "Name and Command are required.", "a valid id is past the check");
  // (not set) chosen on purpose is not held.
  sel.value = "";
  sel.onchange();
  await t.run("saveProfile()");
  assert.strictEqual(t.calls.errors[t.calls.errors.length - 1], "Name and Command are required.");
});

test("the profile editor holds Save for a stored id that is not valid, with the reason under the field already", async () => {
  const t = savePage(DEFS, { model: "Claude Opus 5.6" });
  assert.strictEqual(t.at('[data-optkey="model"]').parent.querySelector(".opt-custom-hint").textContent, BAD_LINE);
  await t.run("saveProfile()");
  assert.deepStrictEqual(t.calls.errors, [BAD_LINE]);
});


// --- Fix round 2: an open, empty "Other..." survives a re-render of the options ------------------------------------------------------

// The editor's real #pf-bin input listener (cut out of app.js) over the real options loop of readForm: the Model option comes back from
// readForm().options as it does on the page (an empty Other... is not in it), and the listener re-renders the options from that.
function binPage(defs, stored, extra) {
  const calls = { errors: [], sent: 0, keepAsked: 0 };
  const rfAt = APP.indexOf("function readForm() {");
  const from = APP.indexOf("  const opts = {};", rfAt);
  const to = APP.indexOf("if (Object.keys(opts).length) p.options = opts;", from) + "if (Object.keys(opts).length) p.options = opts;".length;
  const realOptionsLoop = APP.slice(from, to);
  const binEl = new EvNode("input");
  binEl.value = "claude";
  const t = editorPage(defs, {
    readForm: undefined, pfKeepAsk: () => { calls.keepAsked++; return null; }, syncPfReplyable() {},
    setDialogError: (id, m) => { if (m) calls.errors.push(m); }, pfMovedNote() {}, pfSaveError: (m) => calls.errors.push(m),
    pfMovedLine: () => "", pfBoxReasons: () => [], keepMerge: (p) => p, cdSendProfile: async () => { calls.sent++; return {}; },
  });
  t.els["pf-bin"] = binEl;
  Object.assign(t.els, { "pf-runtime": new Node("div"), "pf-stale": new Node("div") });
  new vm.Script("function readForm() { const p = { name: '', bin: $('pf-bin').value };\n" + realOptionsLoop + "\n return p; }", { filename: "app.js:readForm" }).runInContext(t.ctx);
  const at = APP.indexOf("async function saveProfile(");
  new vm.Script(APP.slice(at, APP.indexOf("\n}\n", at) + 2), { filename: "app.js:saveProfile" }).runInContext(t.ctx);
  const l = APP.indexOf('$("pf-bin").addEventListener("input", () => {');
  assert.ok(l >= 0, "the #pf-bin listener is in app.js");
  new vm.Script(APP.slice(l, APP.indexOf("\n});\n", l) + 5), { filename: "app.js:pf-bin" }).runInContext(t.ctx);
  t.run("renderPfOptions(" + JSON.stringify(stored) + ")");
  return Object.assign(t, { calls, binEl });
}

test("the editor: an open, empty Other... survives the command field's re-render, and Save is still held (a stored model is not cleared)", async () => {
  const t = binPage(DEFS, { model: "opus" });
  const first = t.at('[data-optkey="model"]');
  first.value = "__other__";
  first.onchange();
  t.binEl.dispatchEvent({ type: "input" });
  const sel = t.at('[data-optkey="model"]');
  assert.notStrictEqual(sel, first, "the options were drawn again");
  assert.strictEqual(sel.value, "__other__", "the control still reads Other...");
  assert.strictEqual(sel.parent.querySelector(".opt-custom").hidden, false);
  assert.strictEqual(sel.parent.querySelector(".opt-custom-hint").textContent, EMPTY_LINE);
  await t.run("saveProfile()");
  assert.deepStrictEqual(t.calls.errors, [EMPTY_LINE]);
  assert.strictEqual(t.calls.sent, 0);
  assert.strictEqual(t.calls.keepAsked, 0, "the typed-id check comes before the keep-websites question");
  // A typed id comes through the same re-render, and a listed pick is not held.
  sel.parent.querySelector("input").value = "claude-opus-5-6";
  sel.parent.querySelector("input").oninput();
  t.binEl.dispatchEvent({ type: "input" });
  const again = t.at('[data-optkey="model"]');
  assert.strictEqual(again.value, "__other__");
  assert.strictEqual(again.parent.querySelector("input").value, "claude-opus-5-6");
  again.value = "sonnet";
  again.onchange();
  t.binEl.dispatchEvent({ type: "input" });
  assert.strictEqual(t.at('[data-optkey="model"]').value, "sonnet");
});

test("loading another profile into the editor does not carry the previous profile's open Other...", () => {
  const t = binPage(DEFS, { model: "opus" });
  const first = t.at('[data-optkey="model"]');
  first.value = "__other__";
  first.onchange();
  t.run('renderPfOptions({ model: "haiku" })');
  assert.strictEqual(t.at('[data-optkey="model"]').value, "haiku");
});

// spawnSyncValues (app.js), cut out: the form's own controls are drawn again from the project Start will run, and what the user touched
// is put back. An empty Other... is a touch too: it must not come back as the first choice, which Start would take.
function syncPage() {
  const t = formPage(prof(MODEL), true);
  const planned = prof(Object.assign({}, MODEL, { value: "" }));
  planned.name = "other-project";
  Object.assign(t.box, {
    tierPlannedProfile: () => ({ profile: planned }), accountsCache: [], applySpawnCarry: () => undefined, paintSpawnAccount() {}, spawnTouchedNoteSet() {},
  });
  t.els["spawn-account-row"] = new Node("div");
  t.els["spawn-account-row"].hidden = true;
  const at = APP.indexOf("function spawnSyncValues(");
  new vm.Script(APP.slice(at, APP.indexOf("\n}\n", at) + 2) + "\nvar spawnAcctTouched = false;", { filename: "app.js:spawnSyncValues" }).runInContext(t.ctx);
  return t;
}

test("the spawn form: an open, empty Other... survives spawnSyncValues (a project Start runs changed), and Start is still held", () => {
  const t = syncPage();
  t.run("renderOptions()");
  const first = t.at('[data-key="model"]');
  first.value = "__other__";
  first.onchange();
  assert.strictEqual(t.run("optCustomBlock()"), EMPTY_LINE);
  t.run("spawnSyncValues()");
  const sel = t.at('[data-key="model"]');
  assert.notStrictEqual(sel, first, "the options were drawn again");
  assert.strictEqual(sel.value, "__other__", "still Other..., not the first choice");
  assert.strictEqual(t.run("optCustomBlock()"), EMPTY_LINE, "Start is still held");
  assert.strictEqual(sel.dataset.touched, "1");
  // A typed id comes back typed.
  sel.parent.querySelector("input").value = "claude-opus-5-6";
  sel.parent.querySelector("input").oninput();
  t.run("spawnValuesOf = 'claude'"); // the form shows the first project again
  t.run("spawnSyncValues()");
  assert.strictEqual(t.run("getOptions()").model, "claude-opus-5-6");
});

// #472: the phone's editor has no consequence lines, so the empty Permission mode entry itself says what runs: Manual where
// CuliBox adds it, else what the args in the form (not the saved profile: a Duplicate draft or typed args) or Claude Code decide.
function permEditor(choices, args) {
  const defs = [{ key: "permission_mode", label: "Permission mode", type: "enum", choices, bins: ["claude"] }];
  const t = editorPage(defs);
  t.els["pf-args"] = new Node("textarea", t.box.document);
  t.els["pf-args"].value = (args || []).join("\n");
  new vm.Script(appFn("pfPermUnsetLabel"), { filename: "app.js" }).runInContext(t.ctx);
  t.run("renderPfOptions({})");
  return optionTexts(t.at('[data-optkey="permission_mode"]'))[0];
}

test("the profile editor's empty Permission mode entry says what an unset mode runs, from the args in the form", () => {
  const five = ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"];
  assert.strictEqual(permEditor(five), "(not set: Manual, asks first)");
  assert.strictEqual(permEditor(["plan", "auto", "acceptEdits", "x"]), "(not set: Claude Code's default)");
  assert.strictEqual(permEditor(five, ["--dangerously-skip-permissions"]), "(not set: Bypass, from its arguments)");
  assert.strictEqual(permEditor(five, ["--permission-mode", "bypassPermissions"]), "(not set: Bypass, from its arguments)");
  assert.strictEqual(permEditor(five, ["  --permission-mode=plan  "]), "(not set: its arguments decide)");
  assert.strictEqual(permEditor(five, ["--", "--permission-mode=plan"]), "(not set: Manual, asks first)");
  // Without the helper (an older harness), the entry stays as it was.
  const t = editorPage([{ key: "permission_mode", label: "Permission mode", type: "enum", choices: five, bins: ["claude"] }]);
  t.run("renderPfOptions({})");
  assert.strictEqual(optionTexts(t.at('[data-optkey="permission_mode"]'))[0], "(not set)");
});

test("the profile editor's empty Permission mode entry says Bypass while an older bypass bool is ticked, and redraws when it changes", () => {
  const five = ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"];
  const defs = [
    { key: "permission_mode", label: "Permission mode", type: "enum", choices: five, bins: ["claude"] },
    { key: "yolo", label: "Skip permissions", type: "bool", flag: "--dangerously-skip-permissions", bins: ["claude"] },
  ];
  const t = editorPage(defs);
  t.els["pf-args"] = new Node("textarea", t.box.document);
  new vm.Script(appFn("pfPermUnsetLabel"), { filename: "app.js" }).runInContext(t.ctx);
  // The server passes --dangerously-skip-permissions and adds no Manual (config.UnsetModeAsksFirst), so the entry must not say Manual.
  t.run("renderPfOptions({ yolo: true })");
  assert.strictEqual(optionTexts(t.at('[data-optkey="permission_mode"]'))[0], "(not set: Bypass, from an older setting)");
  t.run("renderPfOptions({ yolo: false })");
  assert.strictEqual(optionTexts(t.at('[data-optkey="permission_mode"]'))[0], "(not set: Manual, asks first)");
  // A bool for another bin does not count.
  const u = editorPage([defs[0], Object.assign({}, defs[1], { bins: ["codex"] })]);
  u.els["pf-args"] = new Node("textarea", u.box.document);
  new vm.Script(appFn("pfPermUnsetLabel"), { filename: "app.js" }).runInContext(u.ctx);
  u.run("renderPfOptions({ yolo: true })");
  assert.strictEqual(optionTexts(u.at('[data-optkey="permission_mode"]'))[0], "(not set: Manual, asks first)");
  // Ticking or unticking the bool redraws the options from the form, like the args do.
  assert.match(APP, /isLegacyBypassDef\(o\)\) ctrl\.onchange = \(\) => renderPfOptions\(readForm\(\)\.options, true\);/);
});

test("the editor redraws its options when the args change, so the empty Permission mode entry follows them", () => {
  assert.match(APP, /\$\("pf-args"\)\.addEventListener\("input", \(\) => \{\s*renderPfOptions\(readForm\(\)\.options, true\);/);
  assert.doesNotMatch(APP, /pfPermSrc/, "no flags kept from the saved profile");
});

// --- Task 13: the "Exact version" group and the reason line (the plan 2026-12-22, slice 3) ------------------------------------------
// The list is GET /api/models: {models: [{id, label, created}], state, checkedAt}. The control takes it as cfg.suggestions, or fetches it
// once per page (spawnform.js optSuggestLoad) when the option says suggest: "models".

const SUGGEST = Object.assign({}, MODEL, { suggest: "models" });
const OK_LIST = {
  models: [
    { id: "claude-sonnet-5-4", label: "Claude Sonnet 5.4", created: "2026-08-01T00:00:00Z" },
    { id: "claude-opus-5-6", label: "Claude Opus 5.6", created: "2026-12-01T00:00:00Z" },
    { id: "claude-haiku-5-0", label: "Claude Haiku 5.0", created: "2026-10-01T00:00:00Z" },
  ],
  state: "ok",
  checkedAt: "2026-12-22T09:30:00Z",
};
const NO_TOKEN = "No model list: CuliBox holds no account token to ask with. Aliases and a typed id still work.";
const CLASSES = ["", "off", "no_account_token", "store_locked", "unreachable", "refused", "bad_answer"];
const groupsOf = (sel) => sel.children.filter((c) => c.tag === "optgroup");
const groupTexts = (g) => g.children.map((o) => o.textContent);
const flatOptions = (sel) => sel.children.flatMap((c) => (c.tag === "optgroup" ? c.children : [c]));

// A control on its own, drawn by the real spawnform.js.
function lone(opt, value, cfg, extra) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const box = Object.assign({ document: doc, console }, extra || {});
  box.globalThis = box;
  const ctx = vm.createContext(box);
  new vm.Script(fs.readFileSync(path.join(STATIC, "spawnform.js"), "utf8"), { filename: "spawnform.js" }).runInContext(ctx);
  const run = (code) => new vm.Script(code).runInContext(ctx);
  return { box, run, sel: run("optSelectWithCustom")(opt, value, cfg) };
}

test("with state ok the select has Latest of each family, Exact version (listed date) newest first, then Other...", () => {
  const { sel } = lone(SUGGEST, "", { none: "(agent default)", suggestions: OK_LIST });
  assert.strictEqual(sel.children[0].textContent, "(agent default)", "the none entry stays first, outside the groups");
  const groups = groupsOf(sel);
  assert.deepStrictEqual(groups.map((g) => g.label), ["Latest of each family", "Exact version (listed 2026-12-22)"]);
  assert.deepStrictEqual(groupTexts(groups[0]), ["fable", "opus", "sonnet", "haiku"]);
  assert.deepStrictEqual(groupTexts(groups[1]), ["Claude Opus 5.6 \u00b7 claude-opus-5-6", "Claude Haiku 5.0 \u00b7 claude-haiku-5-0", "Claude Sonnet 5.4 \u00b7 claude-sonnet-5-4"]);
  assert.deepStrictEqual(groups[1].children.map((o) => o.value), ["claude-opus-5-6", "claude-haiku-5-0", "claude-sonnet-5-4"]);
  const last = sel.children[sel.children.length - 1];
  assert.strictEqual(last.tag, "option", "Other... is a plain option, outside the groups");
  assert.strictEqual(last.textContent, "Other...");
  assert.strictEqual(sel.suggestLine.hidden, true, "no reason with ok");
});

test("a listed label is shown as text, never as markup", () => {
  const { sel } = lone(SUGGEST, "", { suggestions: { models: [{ id: "claude-x-1", label: "<b>Bold</b>", created: "2026-12-01T00:00:00Z" }], state: "ok", checkedAt: "2026-12-22T00:00:00Z" } });
  const o = flatOptions(sel).find((x) => x.value === "claude-x-1");
  assert.strictEqual(o.textContent, "<b>Bold</b> \u00b7 claude-x-1");
  assert.strictEqual(o.children.length, 0, "no element was built from the label");
});

test("a listed entry whose id does not fit the pattern is dropped", () => {
  const list = { models: [{ id: "Claude Opus", label: "x", created: "" }, { id: "-bad", label: "y", created: "" }, { id: "claude-ok-1", label: "Ok", created: "" }], state: "ok", checkedAt: "2026-12-22T00:00:00Z" };
  const { sel } = lone(SUGGEST, "", { suggestions: list });
  assert.deepStrictEqual(groupsOf(sel)[1].children.map((o) => o.value), ["claude-ok-1"]);
});

test("a stored value in the list is selected in the exact group with the hint, one in neither opens on Other...", () => {
  const listed = lone(SUGGEST, "claude-opus-5-6", { suggestions: OK_LIST });
  assert.strictEqual(listed.sel.value, "claude-opus-5-6");
  assert.strictEqual(listed.sel.customWrap.hidden, true, "not Other...");
  assert.strictEqual(listed.sel.suggestLine.hidden, false);
  assert.strictEqual(listed.sel.suggestLine.textContent, HINT, "the hint shows for an exact version too");
  const alias = lone(SUGGEST, "opus", { suggestions: OK_LIST });
  assert.strictEqual(alias.sel.value, "opus");
  assert.strictEqual(alias.sel.suggestLine.hidden, true, "an alias needs no hint");
  const neither = lone(SUGGEST, "claude-opus-4-1", { suggestions: OK_LIST });
  assert.strictEqual(neither.sel.value, "__other__");
  assert.strictEqual(neither.sel.customField.value, "claude-opus-4-1");
  assert.strictEqual(neither.sel.customWrap.hidden, false);
  assert.strictEqual(neither.sel.suggestLine.hidden, true, "Other... carries the hint in its own wrap");
});

test("optCustomSet finds a listed exact id inside its optgroup (it would open Other... if it read only the select's children)", () => {
  const { sel, run } = lone(SUGGEST, "", { suggestions: OK_LIST });
  run("optCustomSet")(sel, "claude-haiku-5-0");
  assert.strictEqual(sel.value, "claude-haiku-5-0");
  assert.strictEqual(sel.customWrap.hidden, true);
  assert.strictEqual(sel.suggestLine.textContent, HINT);
  run("optCustomSet")(sel, "claude-unlisted-1");
  assert.strictEqual(sel.value, "__other__");
  assert.strictEqual(sel.customField.value, "claude-unlisted-1");
  assert.strictEqual(sel.suggestLine.hidden, true);
  run("optCustomSet")(sel, "opus");
  assert.strictEqual(sel.value, "opus");
  assert.strictEqual(sel.suggestLine.hidden, true);
});

test("picking an exact version shows the hint under the control, picking an alias takes it away", () => {
  const { sel } = lone(SUGGEST, "", { suggestions: OK_LIST });
  sel.value = "claude-opus-5-6";
  sel.onchange();
  assert.strictEqual(sel.suggestLine.textContent, HINT);
  assert.strictEqual(sel.suggestLine.hidden, false);
  assert.strictEqual(sel.customWrap.hidden, true);
  sel.value = "sonnet";
  sel.onchange();
  assert.strictEqual(sel.suggestLine.hidden, true);
});

test("without ok there are no groups, the list is as it was, and the line under the control says why", () => {
  for (const state of CLASSES.filter((s) => s !== "ok")) {
    const { sel, run } = lone(SUGGEST, "", { none: "(agent default)", suggestions: { models: [], state, checkedAt: "0001-01-01T00:00:00Z" } });
    assert.strictEqual(groupsOf(sel).length, 0, state);
    assert.deepStrictEqual(sel.children.map((o) => o.textContent), ["(agent default)", "fable", "opus", "sonnet", "haiku", "Other..."], state);
    const why = run("optSuggestReason")(state);
    assert.ok(why.length > 20, "a sentence for " + JSON.stringify(state));
    assert.strictEqual(sel.suggestLine.textContent, why);
    assert.strictEqual(sel.suggestLine.hidden, false);
    assert.ok(!/0001/.test(sel.suggestLine.textContent), "a never-checked date is never printed");
  }
});

test("every state has one plain sentence; every non-ok one ends with the aliases line; no_account_token is the brief's, verbatim", () => {
  const { run } = lone(SUGGEST, "", {});
  const f = run("optSuggestReason");
  assert.strictEqual(f("no_account_token"), NO_TOKEN);
  const seen = new Set();
  for (const c of CLASSES) {
    const s = f(c);
    assert.strictEqual(typeof s, "string", c);
    assert.ok(s.endsWith("Aliases and a typed id still work."), c + ": " + s);
    assert.ok(!seen.has(s), "one sentence per class");
    seen.add(s);
  }
  assert.strictEqual(f("ok"), "");
  assert.strictEqual(f("something_new"), "", "an unknown class says nothing rather than something wrong");
});

test("the reason line shows while Other... is open too, beside the field's own hint", () => {
  const { sel } = lone(SUGGEST, "claude-opus-5-6", { suggestions: { models: [], state: "no_account_token", checkedAt: "0001-01-01T00:00:00Z" } });
  assert.strictEqual(sel.value, "__other__");
  assert.strictEqual(sel.customWrap.hidden, false);
  assert.strictEqual(sel.suggestLine.textContent, NO_TOKEN);
  assert.strictEqual(sel.suggestLine.hidden, false);
});

test("ok with no usable entry, or no suggestions at all, is the flat list and no line", () => {
  for (const s of [null, undefined, { models: [], state: "ok", checkedAt: "2026-12-22T00:00:00Z" }]) {
    const { sel } = lone(MODEL, "", { suggestions: s });
    assert.strictEqual(groupsOf(sel).length, 0);
    assert.deepStrictEqual(sel.children.map((o) => o.textContent), ["fable", "opus", "sonnet", "haiku", "Other..."]);
    assert.strictEqual(sel.suggestLine.hidden, true);
  }
});

test("an ok list with no usable date has the group title without one, and never prints the zero date", () => {
  const { sel } = lone(SUGGEST, "", { suggestions: Object.assign({}, OK_LIST, { checkedAt: "0001-01-01T00:00:00Z" }) });
  assert.strictEqual(groupsOf(sel)[1].label, "Exact version");
});

// --- the one shared request ---------------------------------------------------------------------------------------------------

// A fetch stand-in: records the URLs, answers with `data` (or fails like `fail`) when its gate opens.
function fakeFetch(data, fail) {
  const f = { calls: [], open: null };
  const gate = new Promise((r) => { f.open = r; });
  f.fn = (url) => {
    f.calls.push(url);
    return gate.then(() => {
      if (fail === "network") throw new Error("offline");
      if (fail === "status") return { ok: false, status: 500, json: async () => ({}) };
      if (fail === "json") return { ok: true, status: 200, json: async () => { throw new Error("bad json"); } };
      return { ok: true, status: 200, json: async () => data };
    });
  };
  return f;
}
const settle = () => new Promise((r) => setTimeout(r, 0));

test("an option with suggest requests /api/models once for any number of draws, and the select fills in when the list arrives, keeping the choice", async () => {
  const f = fakeFetch(OK_LIST);
  const t = formPage(prof(SUGGEST, EFFORT), true);
  t.box.fetch = f.fn;
  t.run("renderOptions()");
  t.run("renderOptions()");
  t.run("renderOptions()");
  assert.deepStrictEqual(f.calls, ["/api/models"], "one request for three draws");
  const sel = t.at('[data-key="model"]');
  assert.strictEqual(groupsOf(sel).length, 0, "drawn at once, without the group");
  sel.value = "sonnet";
  f.open();
  await settle();
  assert.deepStrictEqual(groupsOf(sel).map((g) => g.label), ["Latest of each family", "Exact version (listed 2026-12-22)"]);
  assert.strictEqual(sel.value, "sonnet", "the pick is kept");
  assert.strictEqual(f.calls.length, 1);
  t.run("renderOptions()");
  assert.strictEqual(f.calls.length, 1, "a later draw uses the answer it has");
  const again = t.at('[data-key="model"]');
  assert.strictEqual(groupsOf(again).length, 2, "and draws the groups at once");
});

test("the fill-in moves an open Other... holding a now-listed id onto its entry, and leaves a typed unlisted id alone", async () => {
  const f = fakeFetch(OK_LIST);
  const a = formPage(prof(Object.assign({}, SUGGEST, { value: "claude-opus-5-6" })), true);
  a.box.fetch = f.fn;
  a.run("renderOptions()");
  const sel = a.at('[data-key="model"]');
  assert.strictEqual(sel.value, "__other__");
  f.open();
  await settle();
  assert.strictEqual(sel.value, "claude-opus-5-6");
  assert.strictEqual(sel.customWrap.hidden, true);
  const g = fakeFetch(OK_LIST);
  const b = formPage(prof(Object.assign({}, SUGGEST, { value: "claude-unlisted-9" })), true);
  b.box.fetch = g.fn;
  b.run("renderOptions()");
  const sel2 = b.at('[data-key="model"]');
  g.open();
  await settle();
  assert.strictEqual(sel2.value, "__other__");
  assert.strictEqual(sel2.customField.value, "claude-unlisted-9");
});

test("a non-ok answer draws the reason line when it arrives", async () => {
  const f = fakeFetch({ models: [], state: "no_account_token", checkedAt: "0001-01-01T00:00:00Z" });
  const t = formPage(prof(SUGGEST), true);
  t.box.fetch = f.fn;
  t.run("renderOptions()");
  const sel = t.at('[data-key="model"]');
  assert.strictEqual(sel.suggestLine.hidden, true, "nothing is said before the answer");
  f.open();
  await settle();
  assert.strictEqual(sel.suggestLine.textContent, NO_TOKEN);
  assert.strictEqual(sel.suggestLine.hidden, false);
  assert.ok(sel.parent.children.includes(sel.suggestLine), "the line is in the option's row, under the select");
});

test("a request that fails (network, status, bad JSON) gives no groups and no line: the page failed, not the catalog", async () => {
  for (const fail of ["network", "status", "json"]) {
    const f = fakeFetch(OK_LIST, fail);
    const t = formPage(prof(SUGGEST), true);
    t.box.fetch = f.fn;
    t.run("renderOptions()");
    f.open();
    await settle();
    const sel = t.at('[data-key="model"]');
    assert.strictEqual(groupsOf(sel).length, 0, fail);
    assert.strictEqual(sel.suggestLine.hidden, true, fail);
    t.run("renderOptions()");
    assert.strictEqual(f.calls.length, 1, fail + ": no retry storm");
  }
});

// --- the shared request is asked again after its window ----------------------------------------------------------------------------
// The clock is OPT_SUGGEST.now (spawnform.js); the tests set it to a number they move. An answer with state ok is kept 10 minutes, any
// other answer or a failed request (null) 30 seconds.

const NOT_OK = { models: [], state: "no_account_token", checkedAt: "0001-01-01T00:00:00Z" };
// answers: one entry per call (the last repeats): a body, or "fail" for a network failure. Each call answers at once.
function stepFetch(answers) {
  const f = { calls: [] };
  f.fn = (url) => {
    const a = answers[Math.min(f.calls.length, answers.length - 1)];
    f.calls.push(url);
    return a === "fail" ? Promise.reject(new Error("offline")) : Promise.resolve({ ok: true, status: 200, json: async () => a });
  };
  return f;
}
function clocked(f) {
  const t = formPage(prof(SUGGEST, EFFORT), true);
  t.box.fetch = f.fn;
  t.box.clock = 1000000;
  t.run("OPT_SUGGEST.now = () => clock");
  return t;
}

test("two draws inside the window make one request", async () => {
  const f = stepFetch([NOT_OK]);
  const t = clocked(f);
  t.run("renderOptions()");
  await settle();
  t.box.clock += 20 * 1000;
  t.run("renderOptions()");
  t.run("renderOptions()");
  await settle();
  assert.strictEqual(f.calls.length, 1);
});

test("after a null or non-ok answer, a draw 31 seconds later makes a second request, and the picker gets the new answer", async () => {
  for (const first of ["fail", NOT_OK]) {
    const f = stepFetch([first, OK_LIST]);
    const t = clocked(f);
    t.run("renderOptions()");
    await settle();
    t.box.clock += 29 * 1000;
    t.run("renderOptions()");
    await settle();
    assert.strictEqual(f.calls.length, 1, "29 s: still inside the window");
    t.box.clock += 2 * 1000;
    t.run("renderOptions()");
    const sel = t.at('[data-key="model"]');
    await settle();
    assert.strictEqual(f.calls.length, 2, "31 s: asked again");
    assert.strictEqual(groupsOf(sel).length, 2, "the select drawn at the time is filled in when the new answer arrives");
  }
});

test("after an ok answer a draw at 9 minutes makes no request, and at 11 minutes makes one", async () => {
  const f = stepFetch([OK_LIST, OK_LIST]);
  const t = clocked(f);
  t.run("renderOptions()");
  await settle();
  t.box.clock += 9 * 60 * 1000;
  t.run("renderOptions()");
  await settle();
  assert.strictEqual(f.calls.length, 1, "9 min");
  assert.strictEqual(groupsOf(t.at('[data-key="model"]')).length, 2, "drawn from the kept answer");
  t.box.clock += 2 * 60 * 1000;
  t.run("renderOptions()");
  await settle();
  assert.strictEqual(f.calls.length, 2, "11 min");
});

test("draws while a request is in flight share it, in the first load and in a refresh", async () => {
  const f = fakeFetch(OK_LIST);
  const t = clocked(f);
  t.run("renderOptions()");
  t.run("renderOptions()");
  t.box.clock += 60 * 60 * 1000; // the clock moving while the request is out does not start another
  t.run("renderOptions()");
  assert.strictEqual(f.calls.length, 1, "first load");
  f.open();
  await settle();
  t.box.clock += 11 * 60 * 1000;
  const g = fakeFetch(NOT_OK);
  t.box.fetch = g.fn;
  t.run("renderOptions()");
  t.run("renderOptions()");
  t.run("renderOptions()");
  assert.strictEqual(g.calls.length, 1, "refresh: one request for three draws");
  const sel = t.at('[data-key="model"]');
  assert.strictEqual(groupsOf(sel).length, 2, "the old list is still drawn while the refresh is out");
  g.open();
  await settle();
  assert.strictEqual(g.calls.length, 1);
  assert.strictEqual(sel.suggestLine.textContent, NO_TOKEN, "the refreshed answer fills the select");
});

test("a refresh that no longer lists the picked exact id opens Other... with that id, and the value sent stays", async () => {
  const GONE = { models: [{ id: "claude-other-1", label: "Other 1", created: "2026-12-01T00:00:00Z" }], state: "ok", checkedAt: "2026-12-22T00:00:00Z" };
  for (const second of [NOT_OK, GONE]) {
    const f = stepFetch([OK_LIST, second]);
    const t = clocked(f);
    t.run("renderOptions()");
    await settle();
    t.box.clock += 11 * 60 * 1000;
    t.run("renderOptions()"); // the old list is drawn at once and the refresh is asked for
    const sel = t.at('[data-key="model"]');
    assert.strictEqual(groupsOf(sel).length, 2);
    sel.value = "claude-opus-5-6";
    sel.onchange();
    assert.strictEqual(t.run("optCustomValue")(sel), "claude-opus-5-6");
    await settle(); // the refresh answers into this select
    assert.strictEqual(f.calls.length, 2);
    assert.strictEqual(sel.value, "__other__", second.state);
    assert.strictEqual(sel.customWrap.hidden, false);
    assert.strictEqual(sel.customField.value, "claude-opus-5-6");
    assert.strictEqual(t.run("optCustomValue")(sel), "claude-opus-5-6", "the value sent is unchanged");
  }
});

test("a refresh that fails keeps the last ok list for drawing, asks again after 30 s, and a non-ok answer replaces it", async () => {
  const f = stepFetch([OK_LIST, "fail", NOT_OK]);
  const t = clocked(f);
  t.run("renderOptions()");
  await settle();
  t.box.clock += 11 * 60 * 1000;
  t.run("renderOptions()");
  await settle();
  assert.strictEqual(f.calls.length, 2, "refresh after 11 min failed");
  t.run("renderOptions()");
  assert.strictEqual(groupsOf(t.at('[data-key="model"]')).length, 2, "the Exact group survives the blip");
  t.box.clock += 29 * 1000;
  t.run("renderOptions()");
  await settle();
  assert.strictEqual(f.calls.length, 2, "29 s after the failure: no request");
  t.box.clock += 2 * 1000;
  const sel = (t.run("renderOptions()"), t.at('[data-key="model"]'));
  await settle();
  assert.strictEqual(f.calls.length, 3, "31 s after the failure: asked again");
  assert.strictEqual(groupsOf(sel).length, 0, "a non-ok state from the server replaces the list");
  assert.strictEqual(sel.suggestLine.textContent, NO_TOKEN);
});

test("an option without suggest never requests /api/models; a page with no fetch at all does not throw", () => {
  const f = fakeFetch(OK_LIST);
  const t = formPage(prof(MODEL, EFFORT, PLAIN), true);
  t.box.fetch = f.fn;
  t.run("renderOptions()");
  assert.deepStrictEqual(f.calls, []);
  const bare = formPage(prof(SUGGEST), true);
  bare.run("renderOptions()");
  assert.strictEqual(groupsOf(bare.at('[data-key="model"]')).length, 0);
});

test("an option with suggest is a select at every choice count on a phone as well", () => {
  for (const choices of [["a"], ["a", "b", "c", "d"], ["a", "b", "c", "d", "e"]]) {
    const t = formPage(prof(Object.assign({}, SUGGEST, { choices })), false);
    t.box.fetch = fakeFetch(OK_LIST).fn;
    t.run("renderOptions()");
    assert.strictEqual(t.at('[data-key="model"]').tag, "select", choices.length + " choices");
  }
});

test("the editor draws the same: the groups once the list is there, the line under the select, the pick kept", async () => {
  const f = fakeFetch(OK_LIST);
  const t = editorPage([Object.assign({}, DEFS[0], { suggest: "models" })], { fetch: f.fn });
  t.run('renderPfOptions({ model: "opus" })');
  const sel = t.at('[data-optkey="model"]');
  f.open();
  await settle();
  assert.strictEqual(groupsOf(sel).length, 2);
  assert.strictEqual(sel.value, "opus");
  assert.ok(sel.parent.children.includes(sel.suggestLine));
  assert.strictEqual(f.calls.length, 1);
});

test("an entry reads label, a dot, id; an empty or blank label shows the id alone", () => {
  const list = { models: [{ id: "claude-a-1", label: "", created: "2026-12-03T00:00:00Z" }, { id: "claude-b-1", label: "  \t ", created: "2026-12-02T00:00:00Z" }, { id: "claude-c-1", label: " Claude C ", created: "2026-12-01T00:00:00Z" }], state: "ok", checkedAt: "2026-12-22T00:00:00Z" };
  const { sel } = lone(SUGGEST, "", { suggestions: list });
  assert.deepStrictEqual(groupTexts(groupsOf(sel)[1]), ["claude-a-1", "claude-b-1", "Claude C \u00b7 claude-c-1"]);
});

// A late answer must not move what the user is doing: Other... stays put when it was opened on purpose, when its field has the focus,
// and when text was typed in it, even when that text is a listed id. (A stored id in an untouched Other... does move: tested above.)
function lateControl(value, cfg) {
  const f = fakeFetch(OK_LIST);
  const t = lone(SUGGEST, value, cfg || {}, { fetch: f.fn });
  return Object.assign(t, { f });
}
const arrive = async (t) => { t.f.open(); await settle(); };

test("a late list leaves an Other... the caller opened on purpose where it is", async () => {
  const t = lateControl("claude-opus-5-6", { other: true });
  assert.strictEqual(t.sel.value, "__other__");
  await arrive(t);
  assert.strictEqual(groupsOf(t.sel).length, 2, "the list did arrive");
  assert.strictEqual(t.sel.value, "__other__");
  assert.strictEqual(t.sel.customWrap.hidden, false);
  assert.strictEqual(t.sel.customField.value, "claude-opus-5-6");
});

test("a late list leaves an Other... the user picked where it is", async () => {
  const t = lateControl("claude-opus-5-6");
  t.sel.value = "__other__";
  t.sel.onchange();
  t.box.document.activeElement = null; // not the focus: only the pick keeps it
  await arrive(t);
  assert.strictEqual(groupsOf(t.sel).length, 2);
  assert.strictEqual(t.sel.value, "__other__");
  assert.strictEqual(t.sel.customWrap.hidden, false);
});

test("a late list leaves an Other... whose field has the focus where it is", async () => {
  const t = lateControl("claude-opus-5-6");
  assert.strictEqual(t.sel.value, "__other__", "opened by the stored id alone");
  t.sel.customField.focus();
  assert.strictEqual(t.box.document.activeElement, t.sel.customField);
  await arrive(t);
  assert.strictEqual(groupsOf(t.sel).length, 2);
  assert.strictEqual(t.sel.value, "__other__");
  assert.strictEqual(t.sel.customWrap.hidden, false);
});

test("a late list leaves typed text in Other... where it is, a listed id included", async () => {
  const t = lateControl("claude-unlisted-9");
  t.sel.customField.value = "claude-haiku-5-0";
  t.sel.customField.oninput();
  t.box.document.activeElement = null;
  await arrive(t);
  assert.strictEqual(groupsOf(t.sel).length, 2);
  assert.strictEqual(t.sel.value, "__other__");
  assert.strictEqual(t.sel.customField.value, "claude-haiku-5-0");
  assert.strictEqual(t.sel.customWrap.hidden, false);
});
