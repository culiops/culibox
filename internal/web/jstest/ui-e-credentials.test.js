"use strict";
// UI simplify slice E, Credentials (desktop): kinds with nothing in them are one line each under "Not set up yet", Stored
// values and "From config.json" are closed folds that say what is inside, and a repaint keeps folds and focus.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

function page({ width = 900, desktop = true, asPage = true } = {}) {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createElementNS = (_ns, t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  doc.addEventListener = () => {};
  const byId = { "settings-modal": new Node("dialog", doc), "creds-body": new Node("div", doc) };
  byId["settings-modal"].className = asPage ? "as-page" : "";
  byId["creds-body"].clientWidth = width;
  byId["creds-body"].addEventListener = () => {};
  doc.getElementById = (id) => byId[id] || null;
  const box = { document: doc, console, Promise, JSON, Date, setTimeout, clearTimeout, added: [], drawerDesktop: () => desktop, api: async () => ({}) };
  box.globalThis = box;
  const ctx = vm.createContext(box);
  for (const f of ["icons.js", "iconmap.js", "svgicon.js", "pending.js", "store.js", "kitmenu.js", "sessionrow.js", "accessmodel.js", "keephosts.js", "credentials.js"]) {
    new vm.Script(read(f), { filename: f }).runInContext(ctx);
  }
  const lex = (code) => vm.runInContext(code, ctx);
  for (const kind of ["aws", "github", "token", "value"]) {
    box["h_" + kind] = { add: () => box.added.push(kind), edit: () => {}, delete: () => {} };
    lex("credActionHandlers." + kind + " = h_" + kind);
  }
  const body = byId["creds-body"];
  return { box, doc, body, lex, paint: (view) => box.renderCredentials(view) };
}

const VIEW = (over) => Object.assign({ store: { initialized: true, locked: false, platform: "linux" }, aws: [], github_apps: [], tokens: [], values: [], legacy_secrets: [], invalid: [], file_bad: false }, over);
const APP = { name: "test-app", client_id: "Iv1.x", key_ref_kind: "store", source: "web", status: "ok", used_by: [] };
const TOKEN = { name: "s", provider: "sentry", env: ["SENTRY_AUTH_TOKEN"], hosts: ["sentry.io"], value_kind: "store", source: "web", status: "ok", used_by: [] };
const AWS = { name: "prod", account_id: "1", source: "web", source_profile: "p", role_arn: "arn:aws:iam::1:role/r", status: "ok", used_by: [], base: {} };
const VALUES = [{ id: "a", referenced_by: ["token s"] }, { id: "b", referenced_by: [] }];
const LEGACY = [{ name: "ONE", status: "ok" }, { name: "TWO", status: "missing" }];

const sections = (p) => p.body.querySelectorAll("section");
const unset = (p) => p.body.querySelector("section.cred-unset");
const rows = (p) => (unset(p) ? unset(p).querySelectorAll("div.cred-unset-row") : []);
const rowTitles = (p) => rows(p).map((r) => r.querySelector("b").textContent);
const fold = (p, key) => sections(p).find((s) => s.getAttribute("data-group") === key && s.querySelector("button.vfold-t"));

test("kinds with nothing are one line each with help and Add, under Not set up yet, after the filled ones", () => {
  const p = page();
  p.paint(VIEW({ github_apps: [APP] }));
  assert.deepStrictEqual(sections(p).map((s) => s.getAttribute("data-group")), ["github", "unset", "values"]);
  assert.strictEqual(unset(p).querySelector("h2").textContent, "Not set up yet");
  assert.deepStrictEqual(rowTitles(p), ["AWS", "Tokens"]);
  assert.deepStrictEqual(rows(p).map((r) => r.getAttribute("data-group")), ["aws", "tokens"]);
  for (const r of rows(p)) {
    const help = r.querySelector("span").textContent;
    assert.ok(help.length > 0 && help.length <= 80, help);
    assert.strictEqual(r.querySelectorAll("button").length, 1);
    assert.strictEqual(r.querySelector("button").textContent, "Add");
  }
  assert.deepStrictEqual(rows(p).map((r) => r.querySelector("button").getAttribute("aria-label")), ["Add AWS accounts", "Add service token"]);
  assert.doesNotMatch(p.body.textContent, /No AWS accounts yet|No tokens yet/);
});

test("a line's Add runs that kind's add", async () => {
  const p = page();
  p.paint(VIEW({}));
  for (const r of rows(p)) r.querySelector("button").onclick();
  assert.deepStrictEqual(Array.from(p.box.added), ["aws", "github", "token"]);
});

test("every kind empty: the page says what to do first; with one kind filled it does not", () => {
  const p = page();
  p.paint(VIEW({}));
  assert.deepStrictEqual(rowTitles(p), ["AWS", "GitHub Apps", "Tokens"]);
  assert.match(unset(p).textContent, /Start with the account or token your agent needs/);
  p.paint(VIEW({ tokens: [TOKEN] }));
  assert.doesNotMatch(unset(p).textContent, /Start with/);
});

test("nothing empty: no Not set up yet section", () => {
  const p = page();
  p.paint(VIEW({ aws: [AWS], github_apps: [APP], tokens: [TOKEN] }));
  assert.strictEqual(unset(p), null);
});

test("an unreadable credentials file never reads as not set up", () => {
  const p = page();
  p.paint(VIEW({ file_bad: true }));
  assert.strictEqual(unset(p), null);
  assert.match(p.body.textContent, /cannot read/);
});

test("Stored values and From config.json are closed folds, arrow first, with the count and what is missing in the head", () => {
  const p = page();
  p.paint(VIEW({ values: VALUES, legacy_secrets: LEGACY }));
  for (const [key, title, meta, count] of [["values", "Stored values", "Write-only: Replace or Delete", "2"], ["legacy", "From config.json", "1 missing", "2"]]) {
    const sec = fold(p, key);
    assert.ok(sec, key);
    const t = sec.querySelector("button.vfold-t");
    assert.strictEqual(t.children[0].getAttribute("aria-hidden"), "true", "the arrow comes first");
    assert.strictEqual(t.textContent, "\u203a" + title);
    assert.strictEqual(t.getAttribute("aria-expanded"), "false");
    assert.strictEqual(sec.querySelector("div.vfold-b").hidden, true);
    const head = sec.querySelector("div.vfold-h");
    assert.strictEqual(head.querySelector("span.chip").textContent, count);
    assert.match(head.textContent, new RegExp(meta));
  }
  assert.strictEqual(fold(p, "legacy").querySelectorAll("table").length, 1);
});

test("From config.json names invalid ones too, and says nothing extra when all are ready", () => {
  const p = page();
  p.paint(VIEW({ legacy_secrets: [{ name: "A", status: "invalid" }, { name: "B", status: "missing" }] }));
  assert.match(fold(p, "legacy").querySelector("div.vfold-h").textContent, /1 missing, 1 invalid/);
  p.paint(VIEW({ legacy_secrets: [{ name: "A", status: "ok" }] }));
  assert.doesNotMatch(fold(p, "legacy").querySelector("div.vfold-h").textContent, /missing|invalid/);
});

test("no legacy secrets: no From config.json fold; no stored values: the fold stays with Set a value", () => {
  const p = page();
  p.paint(VIEW({}));
  assert.strictEqual(fold(p, "legacy"), undefined);
  const v = fold(p, "values");
  assert.strictEqual(v.querySelector("span.chip").textContent, "0");
  assert.ok(v.querySelectorAll("button").some((b) => b.textContent === "Set a value"));
});

test("a store that could not be read is said in the Stored values head, never as a count of 0", () => {
  const p = page();
  p.paint(VIEW({ tokens: [Object.assign({}, TOKEN, { status: "missing", error: "could not read the store" })] }));
  const v = fold(p, "values");
  assert.match(v.querySelector("div.vfold-h").textContent, /Could not read the store/);
  assert.strictEqual(v.querySelector("span.chip"), null);
  assert.doesNotMatch(v.textContent, /No stored values/);
});

test("open folds and focus survive a repaint", () => {
  const p = page();
  const view = () => VIEW({ values: VALUES, legacy_secrets: LEGACY });
  p.paint(view());
  for (const k of ["values", "legacy"]) fold(p, k).querySelector("button.vfold-t").onclick();
  const del = fold(p, "values").querySelectorAll("button").find((b) => b.getAttribute("aria-label") === "Replace b");
  del.focus();
  p.paint(view());
  for (const k of ["values", "legacy"]) assert.strictEqual(fold(p, k).querySelector("div.vfold-b").hidden, false, k);
  assert.notStrictEqual(p.doc.activeElement, del);
  assert.strictEqual(p.doc.activeElement.getAttribute("aria-label"), "Replace b");
  assert.strictEqual(p.doc.activeElement.focusOpts.preventScroll, true);
});

test("a narrow desktop window has the same lines and folds; the phone and a window of 700px or less do not", () => {
  const narrow = page({ width: 500 });
  narrow.paint(VIEW({ values: VALUES, legacy_secrets: LEGACY }));
  assert.ok(unset(narrow));
  assert.ok(fold(narrow, "values") && fold(narrow, "legacy"));
  for (const opts of [{ asPage: false }, { desktop: false }]) {
    const p = page(opts);
    p.paint(VIEW({ values: VALUES, legacy_secrets: LEGACY }));
    assert.strictEqual(unset(p), null, JSON.stringify(opts));
    assert.match(p.body.textContent, /Legacy secrets/);
    assert.match(p.body.textContent, /No AWS accounts yet/);
  }
});

test("a deep link to an empty kind has a place to land", () => {
  const p = page();
  p.paint(VIEW({}));
  for (const g of ["aws", "github", "tokens"]) assert.ok(p.body.querySelector('[data-group="' + g + '"]'), g);
});
