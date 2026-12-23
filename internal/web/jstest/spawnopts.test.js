"use strict";
// spawnopts.js: New session's options line (UI simplify, slice D). Model, effort, permission mode, name, replies and any other
// option are one line with Change; what must never hide is drawn outside it; Start says why it is off beside the button.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { EvNode, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js"), PANEL = read("spawnpanel.js"), HTML = read("index.html");
const O = require("../static/spawnopts.js");
function fnSource(src, name) {
  const m = new RegExp("(?:async )?function " + name + "\\s*\\(").exec(src);
  assert.ok(m, name + " not found");
  return src.slice(m.index, src.indexOf("\n}\n", m.index) + 2);
}

const MODEL = { key: "model", label: "Model", type: "enum", choices: ["opus", "sonnet"], allowCustom: true, value: "claude-opus-5-6" };
const EFFORT = { key: "effort", label: "Effort", type: "enum", choices: ["low", "high", "max"], value: "high" };
const MODE = { key: "permission_mode", label: "Permission mode", type: "enum", choices: ["manual", "acceptEdits", "auto", "plan", "bypassPermissions"], value: "auto" };
const CRIT = { key: "skip_critical_rm_prompt", label: "Skip the critical-rm prompt", type: "bool", value: true, tier: "box" };
const prof = (over) => Object.assign({ name: "p", claude: true, options: [MODEL, EFFORT, MODE, CRIT] }, over);
const vals = (over) => Object.assign({ model: "claude-opus-5-6", effort: "high", permission_mode: "auto", skip_critical_rm_prompt: true }, over);
const say = (o) => O.spawnOptsParts(Object.assign({ profile: prof(), values: vals(), boxed: true, name: "", replies: null }, o)).map((p) => p.k + p.v).join(" · ");

test("the line names model, effort and permissions, in the spec's words", () => {
  assert.strictEqual(say({}), "opus-5-6 · effort high · permissions Auto");
  assert.strictEqual(say({ values: vals({ model: "sonnet", effort: "max", permission_mode: "acceptEdits" }) }), "sonnet · effort max · permissions Accept edits");
});

test("an option left unset says what that means, never an empty word", () => {
  assert.strictEqual(say({ values: vals({ model: "", effort: "", permission_mode: "" }) }), "model default · effort default · permissions Manual");
  const old = prof({ options: [Object.assign({}, MODE, { choices: ["auto", "plan"] })] });
  assert.strictEqual(say({ profile: old, values: { permission_mode: "" } }), "permissions default", "a list with no Manual: Claude Code's own default");
  assert.strictEqual(say({ profile: prof({ mode_args: true, options: [MODE] }), values: { permission_mode: "" } }), "permissions set by the project's arguments");
});

test("Bypass is said however it comes about: the mode, the project's arguments, or an older bypass option", () => {
  assert.match(say({ values: vals({ permission_mode: "bypassPermissions" }) }), /permissions Bypass/);
  assert.match(say({ profile: prof({ bypass_args: true }), values: vals({ permission_mode: "" }) }), /permissions Bypass/);
  assert.match(say({ profile: prof({ bypass_args: true }) }), /permissions Bypass/, "the arguments win over the Auto in the control");
  const older = prof({ options: [MODE, { key: "yolo", label: "Bypass permissions", type: "bool", bypass: true, value: true }] });
  assert.match(say({ profile: older, values: { permission_mode: "", yolo: true } }), /permissions Bypass/);
});

test("every other value that is not the project's default is listed; a default is not", () => {
  assert.strictEqual(say({ values: vals({ skip_critical_rm_prompt: false }) }), "opus-5-6 · effort high · permissions Auto · Skip the critical-rm prompt off");
  const extra = prof({ options: [MODEL, { key: "verbose", label: "Verbose", type: "bool", value: false }, { key: "style", label: "Style", type: "enum", choices: ["a", "b"], value: "a" }] });
  assert.strictEqual(say({ profile: extra, values: { model: "opus", verbose: false, style: "a" } }), "opus");
  assert.strictEqual(say({ profile: extra, values: { model: "opus", verbose: true, style: "b" } }), "opus · Verbose on · Style b");
  assert.strictEqual(say({ profile: extra, values: { model: "opus", verbose: true, style: "" } }), "opus · Verbose on · Style default");
  assert.strictEqual(say({ name: "  audit  " }), "opus-5-6 · effort high · permissions Auto · name audit");
  assert.strictEqual(say({ replies: { on: true, dflt: false } }), "opus-5-6 · effort high · permissions Auto · replies on");
  assert.strictEqual(say({ replies: { on: false, dflt: true } }), "opus-5-6 · effort high · permissions Auto · replies off");
  assert.strictEqual(say({ replies: { on: true, dflt: true } }), "opus-5-6 · effort high · permissions Auto");
});

test("a box-only option is not listed on Host, where it is not sent; the older bypass key is Permission mode's", () => {
  const v = vals(); delete v.skip_critical_rm_prompt;
  assert.strictEqual(say({ boxed: false, values: v }), "opus-5-6 · effort high · permissions Auto");
  const legacy = prof({ legacy_bypass_key: "yolo", options: [MODE, { key: "yolo", label: "Bypass permissions", type: "bool", value: true }] });
  assert.strictEqual(say({ profile: legacy, values: { permission_mode: "auto" } }), "permissions Auto");
});

test("a project with no options has only its name to say", () => {
  assert.deepStrictEqual(O.spawnOptsParts({ profile: { name: "bash" }, values: {}, boxed: false, name: "", replies: null }), []);
  assert.strictEqual(say({ profile: { name: "bash" }, values: {}, name: "x" }), "name x");
});

const notes = (o) => O.spawnOptsNotes(Object.assign({ profile: prof(), values: vals(), where: { runtime: "box", clone: false }, open: false }, o));
const BY = "Bypass: runs every action without asking.";
const RM = "Your own folder is mounted live. The agent can delete it, and everything in it, without asking.";

test("the Bypass line and the live-folder line stay outside Change", () => {
  const by = vals({ permission_mode: "bypassPermissions" });
  assert.deepStrictEqual(notes({}), []);
  assert.deepStrictEqual(notes({ values: by }), [{ text: BY, warn: false }, { text: RM, warn: true }]);
  assert.deepStrictEqual(notes({ values: by, where: { runtime: "box", clone: true } }), [{ text: BY, warn: false }], "a clone is the agent's own copy");
  assert.deepStrictEqual(notes({ values: by, where: { runtime: "host" } }), [{ text: BY, warn: false }], "Host: Claude Code's own stop stays on");
  assert.deepStrictEqual(notes({ values: vals({ permission_mode: "bypassPermissions", skip_critical_rm_prompt: false }) }), [{ text: BY, warn: false }]);
  assert.deepStrictEqual(notes({ profile: prof({ bypass_args: true }), values: vals({ permission_mode: "" }) }).map((n) => n.text), [BY, RM], "from the project's arguments too");
});

test("with Change open a line is left out only when the control beside it says the same", () => {
  const by = vals({ permission_mode: "bypassPermissions" });
  assert.deepStrictEqual(notes({ values: by, open: true }), []);
  assert.deepStrictEqual(notes({ profile: prof({ bypass_args: true }), values: vals({ permission_mode: "" }), open: true }), [{ text: BY, warn: false }], "the control reads as unset: the line stays");
});

test("why Start is off, in a few words, for each cause", () => {
  const w = O.spawnWhyShort;
  assert.strictEqual(w({ cause: "box", noLayer: true }), "This project needs a box");
  assert.strictEqual(w({ cause: "box", noLayer: false }), "Boxes can't start right now");
  assert.strictEqual(w({ cause: "tier", hostOk: true }), "Pick Host or another folder to start");
  assert.strictEqual(w({ cause: "tier", hostOk: false }), "Pick another folder to start");
  assert.strictEqual(w({ cause: "folder", line: { text: "x. Pick a project folder.", share: false } }), "Pick a project folder to start");
  assert.strictEqual(w({ cause: "folder", line: { text: "x. Pick another folder.", share: false } }), "Pick another folder to start");
  assert.strictEqual(w({ cause: "folder", line: { text: "x", share: true } }), "Share this folder or pick another to start");
  assert.strictEqual(w({ cause: "folder", line: { text: "x", share: true, listOnly: true } }), "Apply the VM folders to start");
  assert.strictEqual(w({ cause: "option", text: "Type a model id, or pick one from the list." }), "Type a model id, or pick one from the list.");
  assert.strictEqual(w({}), "");
});

// --- the page part, over the shared fake DOM ------------------------------------------------------------------------------------
function page(over) {
  const doc = { activeElement: null, createTextNode: (t) => new Text(t) };
  doc.createElement = (t) => new EvNode(t, doc);
  const form = new EvNode("form", doc);
  const els = { spawn: form };
  // The form's own children, in index.html's order (the phone's).
  for (const id of O.SPAWN_DESK_ORDER.length ? formIds() : []) { const n = new EvNode("div", doc); n.id = id; els[id] = n; form.append(n); }
  for (const id of ["spawn-opts-line", "spawn-opts-btn"]) { const n = new EvNode(id.endsWith("btn") ? "button" : "span", doc); n.id = id; els[id] = n; els["spawn-opts"].append(n); }
  for (const id of ["sess-name", "spawn-replyable", "spawn-prompt", "spawn-foot-hint"]) els[id] = new EvNode("input", doc);
  els["sess-name"].value = "";
  const go = new EvNode("button", doc);
  form.querySelector = (sel) => (sel === 'button[type="submit"]' ? go : null);
  form.requestSubmit = () => {};
  const box = Object.assign({
    document: doc, console, window: {}, desktop: true, blockWhy: "",
    $: (id) => els[id] || null,
    drawerDesktop: () => box.desktop,
    currentProfile: () => box.profile, profile: prof(), profiles: [], spawnValuesOf: "p",
    dialogOptions: () => box.values, values: vals(),
    spawnWhere: () => ({ runtime: "box", clone: false }),
    optCustomBlock: () => box.blockWhy,
    spawnSubmitLabel: (d) => (d ? "Start session" : "Spawn ⏎"),
    shortcutHint: () => "Ctrl+↵", IS_MAC: false, setTimeout, isSubmitHotkey: (e) => e.key === "Enter" && e.ctrlKey,
  }, over);
  const ctx = vm.createContext(box);
  new vm.Script(read("spawnform.js"), { filename: "spawnform.js" }).runInContext(ctx);
  ctx.isSubmitHotkey = (e) => e.key === "Enter" && e.ctrlKey; // the registry's chord is shortcuts.js's (shortcuts.test.js)
  new vm.Script(read("spawnopts.js"), { filename: "spawnopts.js" }).runInContext(ctx);
  els["spawn-replies-row"].hidden = true;
  return { box, ctx, els, form, go, doc };
}
// formIds: the ids of #spawn's own children, read from index.html, the buttons' row included.
function formIds() {
  const at = HTML.indexOf('<form id="spawn">');
  const src = HTML.slice(at + '<form id="spawn">'.length, HTML.indexOf("</form>", at));
  const out = [];
  let depth = 0;
  for (const m of src.replace(/<!--[\s\S]*?-->/g, "").matchAll(/<(\/?)(div|span|select|textarea|button|label|input)\b([^>]*)>/g)) {
    if (m[2] === "input") continue;
    if (m[1]) { depth--; continue; }
    if (depth === 0) out.push((/ id="([^"]+)"/.exec(m[3]) || [])[1] || (/ class="([^"]+)"/.exec(m[3]) || [])[1].split(" ")[0]);
    depth++;
  }
  return out;
}

test("the line is drawn as text with the values standing out, and Change opens and closes the options", () => {
  const t = page();
  t.ctx.paintSpawnOpts();
  assert.strictEqual(t.els["spawn-opts-line"].textContent, "opus-5-6 · effort high · permissions Auto");
  assert.deepStrictEqual(t.els["spawn-opts-line"].querySelectorAll("b").map((b) => b.textContent), ["opus-5-6", "high", "Auto"]);
  const btn = t.els["spawn-opts-btn"];
  assert.deepStrictEqual([btn.textContent, btn.getAttribute("aria-expanded")], ["Change", "false"]);
  t.ctx.initSpawnOpts();
  const seen = [];
  for (const id of ["spawn-opts", "spawn-adv", "effort-row"]) { t.els[id].getClientRects = () => [1]; t.els[id].scrollIntoView = () => seen.push(id); }
  for (const id of ["spawn-opt-notes", "spawn-replies-row"]) t.els[id].getClientRects = () => [];
  btn.click();
  assert.deepStrictEqual(seen, ["spawn-adv", "spawn-opts"], "the last row comes on screen, then the line above them");
  assert.ok(t.form.classList.contains("opts-open"));
  assert.deepStrictEqual([btn.textContent, btn.getAttribute("aria-expanded")], ["Hide options", "true"]);
  assert.strictEqual(t.els["spawn-opts-line"].textContent, "For this session only", "the controls say the values now");
  btn.click();
  assert.ok(!t.form.classList.contains("opts-open"));
  t.els["sess-name"].value = "<img src=x>";
  t.ctx.paintSpawnOpts();
  assert.match(t.els["spawn-opts-line"].textContent, /name <img src=x>$/);
  assert.strictEqual(t.els["spawn-opts-line"].querySelectorAll("img").length, 0);
});

test("a change of any control redraws the line (Effort has no other hook)", () => {
  const t = page();
  t.ctx.initSpawnOpts();
  for (const type of ["input", "change", "click"]) {
    t.box.values = vals({ effort: type });
    t.form.dispatchEvent({ type });
    assert.match(t.els["spawn-opts-line"].textContent, new RegExp("effort " + type));
  }
});

test("an open, empty Other… keeps Change open: hiding it would hide why Start waits", () => {
  const t = page({ blockWhy: "Type a model id, or pick one from the list." });
  t.ctx.spawnOptsOpen(true);
  t.ctx.spawnOptsOpen(false);
  assert.ok(t.form.classList.contains("opts-open"));
  t.box.blockWhy = "";
  t.ctx.spawnOptsOpen(false);
  assert.ok(!t.form.classList.contains("opts-open"));
  // The gate opens it (a stored id that does not fit, at open), and every open of the dialog starts closed.
  assert.match(fnSource(PANEL, "syncSpawnGate"), /if \(optWhy && spawnPanelOn\(\) && typeof spawnOptsOpen === "function"\) spawnOptsOpen\(true\);/);
  assert.match(fnSource(APP, "openSpawnDialog"), /spawnOptsReset\(\);[\s\S]*spawnPanelOpen\(\);/, "reset before the gate runs, so the gate can still open it");
});

test("a project with no options says the session names itself", () => {
  const t = page({ profile: { name: "bash" }, values: {} });
  t.ctx.paintSpawnOpts();
  assert.strictEqual(t.els["spawn-opts-line"].textContent, "Named automatically");
});

test("the line shows the project Start runs, not the one picked", () => {
  const other = prof({ name: "q", options: [Object.assign({}, CRIT, { value: false }), MODEL] });
  const t = page({ profiles: [other], spawnValuesOf: "q", values: { model: "opus", skip_critical_rm_prompt: true } });
  t.ctx.paintSpawnOpts();
  assert.strictEqual(t.els["spawn-opts-line"].textContent, "opus · Skip the critical-rm prompt on");
});

test("replies are compared with the project Start runs too: the picked one's default is not the answer", () => {
  const other = prof({ name: "q", replyable: false });
  const t = page({ profile: prof({ replyable: true }), profiles: [other], spawnValuesOf: "q" });
  t.els["spawn-replies-row"].hidden = false;
  t.els["spawn-replyable"].checked = true;
  t.ctx.paintSpawnOpts();
  assert.match(t.els["spawn-opts-line"].textContent, /replies on$/);
});

test("Ctrl+Enter starts from every field and from Start itself, where the dialog can open; another button keeps its own key", () => {
  const t = page();
  let sent = 0;
  t.form.requestSubmit = () => { sent++; };
  const press = (target) => { let stopped = false; t.ctx.spawnSubmitKey({ target, key: "Enter", ctrlKey: true, metaKey: false, preventDefault() { stopped = true; } }); return stopped; };
  t.go.type = "submit"; t.go.tagName = "BUTTON";
  assert.ok(press(t.go), "the browser's own click is stopped: one start, not two");
  assert.strictEqual(sent, 1);
  assert.ok(press(t.els["spawn-prompt"]));
  assert.strictEqual(sent, 2);
  assert.ok(!press({ tagName: "BUTTON", type: "button" }));
  assert.strictEqual(sent, 2);
  assert.ok(!press({ tagName: "INPUT", closest: (s) => (s === "#spawn-unlock" ? {} : null) }), "the unlock form's own field");
});

test("a window that crosses the phone edge with the dialog open repaints what the layouts say differently", () => {
  let cross;
  const seen = [];
  const t = page({ mobileMediaQuery: () => "(max-width: 700px)", window: { matchMedia: () => ({ addEventListener: (_t, f) => { cross = f; } }) },
    paintSpawnChrome: () => seen.push("chrome"), updateRuntimeWarning: () => seen.push("folder"),
    renderTierPick: () => seen.push("cards") });
  t.els["spawn-modal"] = { open: false };
  t.ctx.initSpawnOpts();
  cross();
  assert.deepStrictEqual(seen, ["chrome"], "closed: the next open paints the rest");
  t.els["spawn-modal"].open = true;
  cross();
  assert.deepStrictEqual(seen, ["chrome", "chrome", "cards", "folder"]);
});

test("a repaint of the dialog's words leaves a busy Start alone and relabels one that is only off", () => {
  const t = page({ syncSpawnGate() {} });
  t.ctx.document.querySelector = () => null;
  vm.runInContext(fnSource(APP, "paintSpawnChrome"), t.ctx);
  t.go.disabled = true; // what the phone's gate leaves on a Start that waits
  t.go.textContent = "Spawn ⏎";
  t.ctx.paintSpawnChrome();
  assert.match(t.go.textContent, /^Start session/);
  t.go.setAttribute("aria-busy", "true");
  t.go.textContent = "Starting…";
  t.ctx.paintSpawnChrome();
  assert.strictEqual(t.go.textContent, "Starting…");
});

test("pressing a Start that is off says the reason again to a screen reader", async () => {
  const t = page();
  const g = { blocked: true, cause: "folder", short: "Pick a project folder to start", text: "long" };
  t.ctx.paintSpawnWhy(g);
  t.ctx.spawnWhyReveal(g);
  assert.strictEqual(t.els["spawn-foot-hint"].textContent, "", "emptied, so the same words count as new");
  await new Promise((r) => setTimeout(r, 90));
  assert.strictEqual(t.els["spawn-foot-hint"].textContent, "Pick a project folder to start");
  assert.match(HTML, /<span id="spawn-foot-hint" role="status"><\/span>/);
});

test("on the phone nothing is drawn: no line, no notes, no fold", () => {
  const t = page({ values: vals({ permission_mode: "bypassPermissions" }) });
  t.ctx.spawnOptsOpen(true);
  t.box.desktop = false;
  t.ctx.paintSpawnOpts();
  assert.strictEqual(t.els["spawn-opts-line"].textContent, "");
  assert.strictEqual(t.els["spawn-opt-notes"].children.length, 0);
  const css = read("app.css").replace(/\/\*[\s\S]*?\*\//g, "");
  assert.match(css, /#spawn-opts, #spawn-opt-notes \{ display: none; \}/);
});

test("Tab order follows the screen on the desktop, and the phone gets index.html's order back", () => {
  const ids = formIds();
  assert.ok(ids.includes("spawn-opts") && ids.includes("spawn-opt-notes") && ids.includes("spawn-actions"));
  assert.deepStrictEqual([...O.SPAWN_DESK_ORDER].sort(), [...ids].sort(), "every row of the form has its place");
  const t = page();
  const now = () => t.form.children.map((c) => c.id);
  assert.deepStrictEqual(now(), ids);
  t.els["spawn-ws-row"].focus();
  t.ctx.spawnOptsPlace(true);
  assert.deepStrictEqual(now(), [...O.SPAWN_DESK_ORDER]);
  assert.strictEqual(t.doc.activeElement, t.els["spawn-ws-row"], "the focus stays where it was");
  const i = (id) => O.SPAWN_DESK_ORDER.indexOf(id);
  assert.ok(i("spawn-opts") < i("spawn-name-row") && i("spawn-name-row") < i("effort-row") && i("effort-row") < i("spawn-adv") && i("spawn-adv") < i("spawn-replies-row"));
  t.ctx.spawnOptsPlace(false);
  assert.deepStrictEqual(now(), ids);
});

test("the desktop's CSS order is the same order", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const got = O.SPAWN_DESK_ORDER.filter((id) => id !== "spawn-agent-row" && id !== "spawn-err").map((id) => {
    const sel = id === "spawn-actions" ? "\\.spawn-actions" : "#" + id;
    const m = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].filter((r) => new RegExp("#spawn > [^,{]*" + sel + "(?![\\w-])").test(r[1]) && /(^|[;\s])order:\s*(-?\d+)/.test(r[2]) && !/is-share/.test(r[1]));
    assert.ok(m.length, id + " has an order");
    return Number(/(?:^|[;\s])order:\s*(-?\d+)/.exec(m[0][2])[1]);
  });
  assert.deepStrictEqual(got, [...got].sort((a, b) => a - b));
});

test("Start carries its shortcut, quietly; the reason beside it describes the button while it is off", () => {
  const t = page();
  t.ctx.spawnSubmitPaint(t.go, true);
  assert.strictEqual(t.go.textContent, "Start sessionCtrl+↵");
  const key = t.go.querySelector(".so-key");
  assert.strictEqual(key.getAttribute("aria-hidden"), "true", "the button's name stays Start session");
  assert.strictEqual(t.go.getAttribute("aria-keyshortcuts"), "Control+Enter");
  t.ctx.paintSpawnWhy({ blocked: true, short: "Pick a project folder to start", text: "long" });
  assert.strictEqual(t.els["spawn-foot-hint"].textContent, "Pick a project folder to start");
  assert.strictEqual(t.els["spawn-foot-hint"].title, "long");
  assert.strictEqual(t.go.getAttribute("aria-describedby"), "spawn-foot-hint");
  t.ctx.paintSpawnWhy({ blocked: false });
  assert.deepStrictEqual([t.els["spawn-foot-hint"].textContent, t.go.getAttribute("aria-describedby")], ["", null]);
  // The phone: one text node, as index.html has it.
  t.ctx.spawnSubmitPaint(t.go, false);
  assert.deepStrictEqual([t.go.textContent, t.go.children.length, t.go.getAttribute("aria-keyshortcuts")], ["Spawn ⏎", 0, null]);
});

test("a press on a Start that is off posts nothing; the desktop writes no second copy of the reason", () => {
  const submit = APP.slice(APP.indexOf('$("spawn").addEventListener("submit"'), APP.indexOf("// The row's actions menu."));
  assert.match(submit, /if \(gate\.blocked\) \{\s*if \(drawerDesktop\(\)\) \{\s*spawnWhyReveal\(gate\);[^\n]*\s*return;\s*\}\s*spawnGateErr = gate\.text;\s*setDialogError\("spawn-modal", gate\.text\);\s*return;/);
});

test("the dialog opens on the first message, or on Start when there is none; the phone on the name", () => {
  const t = page();
  t.els["spawn-prompt-row"].hidden = false;
  t.ctx.spawnFocusOpen();
  assert.strictEqual(t.doc.activeElement, t.els["spawn-prompt"]);
  t.els["spawn-prompt-row"].hidden = true;
  t.ctx.spawnFocusOpen();
  assert.strictEqual(t.doc.activeElement, t.go);
  t.box.desktop = false;
  t.ctx.spawnFocusOpen();
  assert.strictEqual(t.doc.activeElement, t.els["sess-name"]);
});
