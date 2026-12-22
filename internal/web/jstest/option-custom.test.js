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
