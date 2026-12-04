"use strict";
// #387: the New session form survives the macOS share detour. The pure half is spawnform.js's (build, parse and its two-hour
// expiry, the prefill, the one-line note); the page half (app.js: spawnShareDraftSave / Take / ApplyDone, applySpawnPrefill and the
// two ends of openSpawnDialog) is cut out of the source and run on the fake DOM with a fake sessionStorage.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");
const F = require("../static/spawnform.js");
const { tierWhere } = require("../static/tierpick.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const APP = read("app.js");
function appFn(name) {
  const m = new RegExp("^(?:async )?function " + name + "\\(", "m").exec(APP);
  assert.ok(m, name + " is in app.js");
  return APP.slice(m.index, APP.indexOf("\n}\n", m.index) + 2);
}

const NOW = 1_800_000_000_000;
const HOUR = 3600 * 1000;
const form = { agent: "claude", cwd: "/Users/u/code/api", name: "api fix", prompt: "Read TASK.md and do what it says", tier: "clone" };

test("spawnShareDraftBuild: the stored record, strings only, tier a card or empty", () => {
  assert.deepStrictEqual(F.spawnShareDraftBuild(form, NOW), { v: 1, at: NOW, ...form });
  assert.deepStrictEqual(F.spawnShareDraftBuild({ agent: 1, cwd: null, name: {}, prompt: [], tier: "weird" }, NOW), { v: 1, at: NOW, agent: "", cwd: "", name: "", prompt: "", tier: "" });
  assert.strictEqual(F.spawnShareDraftBuild({ ...form, tier: "" }, NOW).tier, "");
  assert.strictEqual(F.SPAWN_SHARE_DRAFT_KEY, "culibox.spawnShareDraft");
});

test("spawnShareDraftParse: a fresh draft comes back; two hours is the limit; junk is null", () => {
  const raw = JSON.stringify(F.spawnShareDraftBuild(form, NOW));
  assert.deepStrictEqual(F.spawnShareDraftParse(raw, NOW + 5 * 60 * 1000), { v: 1, at: NOW, ...form });
  assert.ok(F.spawnShareDraftParse(raw, NOW + 2 * HOUR), "exactly two hours is still fresh");
  assert.strictEqual(F.spawnShareDraftParse(raw, NOW + 2 * HOUR + 1), null, "older than two hours is dropped");
  assert.strictEqual(F.spawnShareDraftParse(raw, NOW - 2 * 60 * 1000), null, "stamped well ahead of this clock");
  for (const bad of ["", "not json", "null", "[]", "42", '{"v":2,"at":1}', JSON.stringify({ ...JSON.parse(raw), v: 2 }),
    JSON.stringify({ ...JSON.parse(raw), prompt: 5 }), JSON.stringify({ ...JSON.parse(raw), at: "x" }), JSON.stringify({ ...JSON.parse(raw), tier: "weird" })]) {
    assert.strictEqual(F.spawnShareDraftParse(bad, NOW), null, JSON.stringify(bad));
  }
  assert.strictEqual(F.spawnShareDraftParse(null, NOW), null);
});

test("spawnShareDraftPrefill: the user's own form back (name and first message too), unlike Duplicate's spawnPrefill", () => {
  const d = F.spawnShareDraftBuild(form, NOW);
  assert.deepStrictEqual(F.spawnShareDraftPrefill(d, true, tierWhere("clone")),
    { agent: "claude", cwd: "/Users/u/code/api", runtime: "box", clone: true, account: "", options: {}, draft: true, shared: true, name: "api fix", prompt: "Read TASK.md and do what it says" });
  const none = F.spawnShareDraftPrefill({ ...d, tier: "" }, false, tierWhere(""));
  assert.strictEqual(none.runtime, "");
  assert.strictEqual(none.clone, undefined);
  assert.strictEqual(none.shared, false);
  assert.strictEqual(F.spawnShareDraftPrefill(d, undefined, tierWhere("host")).runtime, "host");
  // Duplicate's rule stands: a session's prefill never carries the name or a first message.
  const dup = F.spawnPrefill({ agent: "claude", name: "api fix", cwd: "/w", prompt: "x", options: {} });
  assert.ok(!("name" in dup) && !("prompt" in dup) && !("draft" in dup));
});

test("spawnShareNote: one line, kept in front of the carry note", () => {
  assert.strictEqual(F.SPAWN_SHARE_DONE_NOTE, "VM folders applied. Check and start the session.");
  assert.strictEqual(F.spawnShareNote(""), "VM folders applied. Check and start the session.");
  assert.strictEqual(F.spawnShareNote(null), "VM folders applied. Check and start the session.");
  assert.strictEqual(F.spawnShareNote("Not carried over: Bypass."), "VM folders applied. Check and start the session. Not carried over: Bypass.");
});

// A page with the form's fields, a fake sessionStorage and the spies the draft functions call.
function page(over = {}) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const els = {};
  for (const id of ["agent", "sess-name", "spawn-prompt", "spawn-carry-note"]) els[id] = new Node("input", doc);
  els.agent.value = form.agent;
  els["sess-name"].value = form.name;
  els["spawn-prompt"].value = form.prompt;
  els["spawn-carry-note"].hidden = true;
  const store = {};
  const calls = [];
  const box = Object.assign({
    document: doc, console, JSON, Date: { now: () => NOW },
    $: (id) => els[id] || null,
    getCwd: () => form.cwd,
    tierPicked: "clone",
    tierWhere,
    spawnOpening: false,
    spawnBusy: false,
    sessionStorage: {
      getItem: (k) => (Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null),
      setItem: (k, v) => { store[k] = String(v); },
      removeItem: (k) => { delete store[k]; },
    },
    openSpawnDialog: (agent, prefill) => { calls.push(["open", agent, prefill]); },
    setSpawnCwd: (p) => calls.push(["cwd", p]),
    setSegValue: () => {}, tierApplyRuntime: (rt, c) => calls.push(["tier", rt, c]), boxRuntime: "runc",
    updateRuntimeWarning: () => {}, syncSpawnExtras: () => {},
  }, F, over);
  box.globalThis = box;
  const ctx = vm.createContext(box);
  els.spawn = new Node("div", doc);
  els["runtime-seg"] = new Node("div", doc);
  vm.runInContext(["spawnShareDraftSave", "spawnShareDraftTake", "spawnShareApplyDone", "applySpawnPrefill", "spawnCarryNoteSet"].map(appFn).join("\n"), ctx);
  return { ctx, els, store, calls };
}
const KEY = F.SPAWN_SHARE_DRAFT_KEY;

test("spawnShareDraftSave writes the form to sessionStorage", () => {
  const p = page();
  p.ctx.spawnShareDraftSave();
  assert.deepStrictEqual(JSON.parse(p.store[KEY]), { v: 1, at: NOW, ...form });
  // A storage that throws (off, full) never throws out of the click.
  const bad = page({ sessionStorage: { getItem() { throw new Error("off"); }, setItem() { throw new Error("full"); }, removeItem() { throw new Error("off"); } } });
  assert.doesNotThrow(() => bad.ctx.spawnShareDraftSave());
  assert.strictEqual(bad.ctx.spawnShareDraftTake(), null);
});

test("spawnShareDraftTake: reading takes it, so one draft restores once; a stale one is dropped and gone", () => {
  const p = page();
  p.ctx.spawnShareDraftSave();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.ctx.spawnShareDraftTake())), { v: 1, at: NOW, ...form });
  assert.strictEqual(p.store[KEY], undefined, "cleared by the read");
  assert.strictEqual(p.ctx.spawnShareDraftTake(), null, "a second read finds nothing");
  p.store[KEY] = JSON.stringify(F.spawnShareDraftBuild(form, NOW - 3 * HOUR));
  assert.strictEqual(p.ctx.spawnShareDraftTake(), null, "older than two hours");
  assert.strictEqual(p.store[KEY], undefined, "and removed");
  p.store[KEY] = "garbage";
  assert.strictEqual(p.ctx.spawnShareDraftTake(), null);
  assert.strictEqual(p.store[KEY], undefined);
});

test("Apply done reopens New session once with the draft; the share note says why", () => {
  const p = page();
  p.ctx.spawnShareDraftSave();
  p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
  assert.strictEqual(p.calls.length, 1);
  const [, agent, pf] = p.calls[0];
  assert.strictEqual(agent, "claude");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(pf)), { agent: "claude", cwd: form.cwd, runtime: "box", clone: true, account: "", options: {}, draft: true, shared: true, name: form.name, prompt: form.prompt });
  p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
  assert.strictEqual(p.calls.length, 1, "the draft is gone: at most once per draft");
});

test("Apply done does nothing without a fresh draft, on a failed Apply, or for any other change of state", () => {
  const p = page();
  p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
  assert.deepStrictEqual(p.calls, [], "no draft");
  p.ctx.spawnShareDraftSave();
  for (const [prev, job] of [[{ state: "running" }, { state: "failed" }], [{ state: "running" }, { state: "running" }], [{ state: "done" }, { state: "done" }], [null, { state: "done" }], [{ state: "running" }, null]]) {
    p.ctx.spawnShareApplyDone(prev, job);
  }
  assert.deepStrictEqual(p.calls, [], "a failure keeps the draft; nothing else restores");
  assert.ok(p.store[KEY], "the draft is still there after a failed Apply");
  p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
  assert.strictEqual(p.calls.length, 1, "the next successful Apply restores it");
  // A stale draft is not restored.
  p.ctx.spawnShareDraftSave();
  p.store[KEY] = JSON.stringify(F.spawnShareDraftBuild(form, NOW - 3 * HOUR));
  p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
  assert.strictEqual(p.calls.length, 1);
});

test("Apply done while an open or a start is in flight leaves the draft for the next open", () => {
  for (const over of [{ spawnOpening: true }, { spawnBusy: true }]) {
    const p = page(over);
    p.ctx.spawnShareDraftSave();
    p.ctx.spawnShareApplyDone({ state: "running" }, { state: "done" });
    assert.deepStrictEqual(p.calls, [], JSON.stringify(over));
    assert.ok(p.store[KEY], "kept: a start in flight would clear the form, and the draft with it");
  }
});

test("applySpawnPrefill: a draft puts back the name and first message as values; a Duplicate prefill still does not", () => {
  const p = page();
  const xss = '<img src=x onerror=alert(1)>"\'';
  const pf = F.spawnShareDraftPrefill(F.spawnShareDraftBuild({ ...form, name: xss, prompt: xss + "\nline two" }, NOW), false, tierWhere("clone"));
  p.els["sess-name"].value = "typed since";
  p.els["spawn-prompt"].value = "typed since";
  p.ctx.applySpawnPrefill(pf);
  assert.strictEqual(p.els["sess-name"].value, xss);
  assert.strictEqual(p.els["spawn-prompt"].value, xss + "\nline two");
  assert.strictEqual(p.els["sess-name"].children.length, 0, "a value, never markup");
  assert.deepStrictEqual(p.calls.filter((c) => c[0] === "cwd" || c[0] === "tier"), [["cwd", form.cwd], ["tier", "box", true]]);
  assert.strictEqual(p.els["spawn-carry-note"].hidden, true, "restored by a plain open: no applied line");
  assert.ok(!p.els["spawn-carry-note"].classList.contains("is-share"));
  // after Apply: the line
  p.ctx.applySpawnPrefill(F.spawnShareDraftPrefill(F.spawnShareDraftBuild(form, NOW), true, tierWhere("")));
  assert.strictEqual(p.els["spawn-carry-note"].textContent, "VM folders applied. Check and start the session.");
  assert.strictEqual(p.els["spawn-carry-note"].hidden, false);
  assert.ok(p.els["spawn-carry-note"].classList.contains("is-share"), "drawn at the top of the form");
  p.ctx.spawnCarryNoteSet("");
  assert.ok(!p.els["spawn-carry-note"].classList.contains("is-share"), "the next note or a hide puts it back");
  // Duplicate
  p.els["sess-name"].value = "mine";
  p.els["spawn-prompt"].value = "mine too";
  p.ctx.applySpawnPrefill(F.spawnPrefill({ agent: "claude", name: "dup", cwd: "/w", options: {} }));
  assert.strictEqual(p.els["sess-name"].value, "mine");
  assert.strictEqual(p.els["spawn-prompt"].value, "mine too");
});

test("applySpawnPrefill: the share line goes in front of a carry note already on the form", () => {
  const p = page();
  p.els["spawn-carry-note"].textContent = "Not carried over: Bypass.";
  p.ctx.applySpawnPrefill(F.spawnShareDraftPrefill(F.spawnShareDraftBuild(form, NOW), true, tierWhere("box")));
  assert.strictEqual(p.els["spawn-carry-note"].textContent, "VM folders applied. Check and start the session. Not carried over: Bypass.");
});

test("the wiring: both share buttons save, a plain open takes the draft, Apply done calls the hook, the hint says so", () => {
  const share = fnSourceOf("paintSpawnWsCheck");
  assert.ok(share.indexOf("spawnShareDraftSave()") > 0 && share.indexOf("spawnShareDraftSave()") < share.indexOf('closeDialog("spawn-modal")'));
  const open = appFn("openSpawnDialog");
  assert.match(open, /if \(!preselectAgent && !prefill\) \{\s*const draft = spawnShareDraftTake\(\);/);
  assert.match(open, /prefill = spawnShareDraftPrefill\(draft, false, tierWhere\(draft\.tier\)\);/);
  assert.match(open, /prefill\.draft !== true/, "the remembered model, effort and account still apply under a draft");
  assert.ok(open.indexOf("spawnShareDraftTake()") < open.indexOf("pickSpawnProfile("), "before the profile is chosen");
  assert.match(read("vmapply.js"), /if \(typeof spawnShareApplyDone === "function"\) spawnShareApplyDone\(prev, vmaJob\);/);
  assert.strictEqual(F.spawnShareDraftPrefill.length, 3);
  // The reopen after Apply puts the focus on the note (tabindex -1), never on a field that submits on Enter.
  assert.match(open, /if \(prefill && prefill\.shared === true\) \$\("spawn-carry-note"\)\.focus\(\);\s*else \$\("sess-name"\)\.focus\(\);/);
  assert.match(read("index.html"), /<div class="span2 form-hint" id="spawn-carry-note" tabindex="-1" role="status" hidden><\/div>/);
  assert.match(read("desktop.css"), /#spawn > #spawn-carry-note\.is-share \{ order: -1; \}/, "top of the form on the desktop");
  assert.match(read("app.css"), /#spawn > #spawn-carry-note\.is-share \{ order: -1; \}/, "and on the phone (a grid)");
  assert.match(appFn("applySpawnPrefill"), /spawnCarryNoteSet\(spawnShareNote\(\$\("spawn-carry-note"\)\.textContent\), true\)/);
  assert.match(appFn("spawnShareApplyDone"), /spawnOpening \|\| spawnBusy/);
  const html = read("index.html");
  assert.ok(html.indexOf('<script src="/spawnform.js">') < html.indexOf('<script src="/app.js">'), "the pure half loads first");
  assert.match(read("vmfolders.js"), /After you add it, Apply restarts the VM; New session then opens again with what you typed\./);
  // values only: nothing of the draft goes through markup
  const body = [appFn("spawnShareDraftSave"), appFn("spawnShareDraftTake"), appFn("spawnShareApplyDone"), appFn("applySpawnPrefill")].join("\n");
  assert.doesNotMatch(body, /innerHTML|insertAdjacentHTML|outerHTML/);
});
function fnSourceOf(name) { return appFn(name); }
