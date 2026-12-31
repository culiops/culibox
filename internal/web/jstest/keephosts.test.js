"use strict";
// keephosts.js (#414 D9): the first credential asks which recently reached websites to keep. The model and the panel run in a vm
// context with NO require (they are classic-script globals), beside accessmodel.js, whose accSharedHost / accAllowText they use, and
// profileform.js, whose pfHostLock keepTrigger asks.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");

function load(over) {
  const doc = { createElement: (t) => new Node(t, doc) };
  const box = Object.assign({ document: doc, console, Promise, JSON, Set, Array, Object, String, Number, calls: [] }, over);
  const ctx = vm.createContext(box);
  for (const f of ["accessmodel.js", "profileform.js", "keephosts.js"]) new vm.Script(fs.readFileSync(path.join(STATIC, f), "utf8"), { filename: f }).runInContext(ctx);
  return { ctx, box, run: (code) => vm.runInContext(code, ctx) };
}
// vm objects have another realm's prototypes: round-trip them through JSON before deepStrictEqual.
const plain = (v) => JSON.parse(JSON.stringify(v));

const REPLY = { hosts: [{ host: "storage.googleapis.com", count: 9 }, { host: "pypi.org", count: 520 }], history: true, truncated: false };
const SHARED_LINE = "This host stores files for anyone: allowing it lets the agent upload data there.";

test("keepTrigger: only false → true, never with egress_open (Review Focus 3)", () => {
  const t = load();
  assert.strictEqual(t.run('keepTrigger({}, { aws_connections: ["s"] })'), true);
  assert.strictEqual(t.run('keepTrigger({ tokens: ["t"] }, { tokens: ["t"], aws_connections: ["s"] })'), false);
  assert.strictEqual(t.run('keepTrigger({}, { github: { owners: [] } })'), true);
  assert.strictEqual(t.run('keepTrigger({}, { aws_connections: ["s"], egress_open: true })'), false);
  assert.strictEqual(t.run('keepTrigger({}, { egress_allow: ["a.io"] })'), false);
  assert.strictEqual(t.run('keepTrigger({}, { aws: { source_profile: "x" } })'), true, "inline AWS counts");
  assert.strictEqual(t.run('keepTrigger({}, { tokens: ["t"] })'), true);
  assert.strictEqual(t.run('keepTrigger({}, { aws_connections: [], tokens: [] })'), false, "empty lists bind nothing");
  assert.strictEqual(t.run('keepTrigger({ aws: {} }, { aws: {}, tokens: ["t"] })'), false, "already bound is not a first binding");
  assert.strictEqual(t.run("keepTrigger({}, null)"), false);
  // The draft is the document as it will be sent: one that stays on Host has no list to be cut by; one that names no tier may be a box.
  assert.strictEqual(t.run('keepTrigger({}, { tokens: ["t"], runtime: "host" })'), false);
  assert.strictEqual(t.run('keepTrigger({ runtime: "host" }, { tokens: ["t"], runtime: "box" })'), true);
  assert.strictEqual(t.run('keepTrigger({}, { tokens: ["t"], runtime: "" })'), true);
  // ... unless something else keeps the project on Box (its list row says so): that box gets the list.
  const host = '{ tokens: ["t"], runtime: "host" }';
  assert.strictEqual(t.run("keepTrigger({}, " + host + ', { runtime: "host", host_drops: ["DOCKER_HOST (box only)"] })'), true);
  assert.strictEqual(t.run("keepTrigger({}, " + host + ', { runtime: "host", box_only: true })'), true);
  assert.strictEqual(t.run("keepTrigger({}, " + host + ', { runtime: "host" })'), false);
  assert.strictEqual(t.run("keepTrigger({}, " + host + ", null)"), false);
  assert.strictEqual(t.run('keepTrigger({}, { tokens: ["t"], runtime: "host", egress_open: true }, { host_drops: ["x"] })'), false);
});

test("pfBound mirrors config.Bindings.Any", () => {
  const t = load();
  assert.strictEqual(t.run("pfBound({})"), false);
  assert.strictEqual(t.run("pfBound(null)"), false);
  assert.strictEqual(t.run('pfBound({ aws_connections: ["a"] })'), true);
  assert.strictEqual(t.run('pfBound({ github: { owners: ["o"] } })'), true);
  assert.strictEqual(t.run('pfBound({ tokens: ["t"] })'), true);
  assert.strictEqual(t.run('pfBound({ aws: { source_profile: "p" } })'), true);
  assert.strictEqual(t.run('pfBound({ egress_allow: ["a.io"], context_paths: ["/x"] })'), false);
});

test("keepModel: shared file hosts unchecked, others checked, most used first; none; skip", () => {
  const t = load();
  const m = plain(t.run("keepModel(" + JSON.stringify(REPLY) + ")"));
  assert.strictEqual(m.state, "list");
  assert.deepStrictEqual(m.rows.map((r) => [r.host, r.count, r.checked, r.shared]), [["pypi.org", 520, true, false], ["storage.googleapis.com", 9, false, true]]);
  assert.strictEqual(t.run("keepModel({ hosts: [], history: false }).state"), "none");
  assert.strictEqual(t.run("keepModel({ hosts: [], history: true }).state"), "skip");
  assert.strictEqual(t.run("keepModel({ hosts: [], history: true, truncated: true }).truncated"), true);
  assert.strictEqual(t.run("keepModel(null).state"), "skip");
  assert.strictEqual(t.run('keepModel({ hosts: [{ host: "x.blob.core.windows.net", count: 1 }], history: true }).rows[0].checked'), false, "a wildcard shared host is unchecked too");
});

test("keepMerge appends checked hosts once; unchecking all equals without", () => {
  const t = load();
  assert.deepStrictEqual(plain(t.run('keepMerge({ egress_allow: ["a.io"] }, ["b.io", "a.io"]).egress_allow')), ["a.io", "b.io"]);
  assert.deepStrictEqual(plain(t.run("keepMerge({}, [])")), {});
  assert.deepStrictEqual(plain(t.run('keepMerge({ name: "p" }, ["x.io", "x.io"])')), { name: "p", egress_allow: ["x.io"] });
  const draft = { name: "p", egress_allow: ["a.io"] };
  const out = t.run("(d) => keepMerge(d, ['b.io'])")(draft);
  assert.deepStrictEqual(draft, { name: "p", egress_allow: ["a.io"] }, "the draft is not changed");
  assert.deepStrictEqual(plain(out.egress_allow), ["a.io", "b.io"]);
});

test("keepMerge stays within the 32 an egress_allow may hold", () => {
  const t = load();
  const have = Array.from({ length: 30 }, (_, i) => "h" + i + ".io");
  const out = plain(t.run("(have) => keepMerge({ egress_allow: have }, ['n1.io', 'n2.io', 'n3.io', 'n4.io'])")(have));
  assert.strictEqual(out.egress_allow.length, 32);
  assert.deepStrictEqual(out.egress_allow.slice(30), ["n1.io", "n2.io"]);
  assert.strictEqual(plain(t.run("(have) => keepMerge({ egress_allow: have }, ['n1.io'])")(have.concat(["z.io", "y.io"]))).egress_allow.length, 32, "a full list takes nothing");
});

test("keepSaveLabel", () => {
  const t = load();
  assert.strictEqual(t.run("keepSaveLabel(4)"), "Save with 4 websites");
  assert.strictEqual(t.run("keepSaveLabel(1)"), "Save with 1 website");
});

test("the copy is the spec's, verbatim", () => {
  const t = load();
  assert.strictEqual(t.run("KEEP_TITLE"), "Keep these websites reachable?");
  assert.strictEqual(t.run("KEEP_BODY"), "Once this project holds credentials, its box reaches only the built-in list and the websites you keep. Its box sessions reached these in the last 30 days:");
  assert.strictEqual(t.run("KEEP_RISK"), "These websites can also receive data from a box that now holds credentials.");
  assert.strictEqual(t.run("KEEP_NONE"), "This project has not run in a box yet, so there is nothing to keep. A website its box is refused later shows on the session's Access tab with Allow.");
  assert.strictEqual(t.run("KEEP_WITHOUT"), "Save without them");
});

function panel(t, extra) {
  const got = { saved: null, without: 0 };
  const el = t.run("(reply, h) => keepPanel(keepModel(reply), h)")(REPLY, { onSave: (h) => { got.saved = plain(h); }, onWithout: () => { got.without++; } });
  return { el, got, ...extra };
}
const buttons = (el) => el.querySelectorAll("button").filter((b) => !b.hidden);

test("keepPanel draws title, body, rows with counts, the shared line, the risk line and two buttons", () => {
  const t = load();
  const { el, got } = panel(t);
  assert.strictEqual(el.querySelector(".keep-title").textContent, "Keep these websites reachable?");
  assert.ok(el.querySelector(".keep-body").textContent.startsWith("Once this project holds credentials"));
  const rows = el.querySelectorAll(".keep-row");
  assert.strictEqual(rows.length, 2);
  assert.deepStrictEqual(rows.map((r) => [r.querySelector(".keep-host").textContent, r.querySelector(".keep-count").textContent, r.querySelector("input").checked]),
    [["pypi.org", "520", true], ["storage.googleapis.com", "9", false]]);
  assert.strictEqual(rows[0].querySelector(".keep-shared"), null);
  assert.strictEqual(rows[1].querySelector(".keep-shared").textContent, SHARED_LINE);
  assert.strictEqual(el.querySelector(".keep-risk").textContent, "These websites can also receive data from a box that now holds credentials.");
  assert.deepStrictEqual(buttons(el).map((b) => b.textContent), ["Save with 1 website", "Save without them"]);
  // Ticking the shared host relabels the first button and sends both hosts.
  const cb = rows[1].querySelector("input");
  cb.checked = true; cb.onchange();
  assert.deepStrictEqual(buttons(el).map((b) => b.textContent), ["Save with 2 websites", "Save without them"]);
  buttons(el)[0].onclick();
  assert.deepStrictEqual(got.saved, ["pypi.org", "storage.googleapis.com"]);
  assert.strictEqual(got.without, 0);
});

test("keepPanel: unticking every row hides 'Save with' and leaves 'Save without them', which calls onWithout", () => {
  const t = load();
  const { el, got } = panel(t);
  const first = el.querySelectorAll(".keep-row")[0].querySelector("input");
  first.checked = false; first.onchange();
  assert.deepStrictEqual(buttons(el).map((b) => b.textContent), ["Save without them"]);
  buttons(el)[0].onclick();
  assert.strictEqual(got.without, 1);
  assert.strictEqual(got.saved, null);
  // Ticking one again brings it back.
  first.checked = true; first.onchange();
  assert.deepStrictEqual(buttons(el).map((b) => b.textContent), ["Save with 1 website", "Save without them"]);
});

test("keepPanel: a host reaches the DOM as text, never as markup", () => {
  const t = load();
  const evil = '<img src=x onerror="alert(1)">.example.com';
  const el = t.run("(r) => keepPanel(keepModel(r), {})")({ hosts: [{ host: evil, count: 3 }], history: true });
  assert.strictEqual(el.querySelector(".keep-host").textContent, evil);
  assert.strictEqual(el.querySelectorAll("img").length, 0);
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(fs.readFileSync(path.join(STATIC, "keephosts.js"), "utf8").replace(/\/\/.*$/gm, "")));
});

test("keepPanel: a truncated list says so", () => {
  const t = load();
  const el = t.run("(r) => keepPanel(keepModel(r), {})")({ hosts: [{ host: "a.io", count: 1 }], history: true, truncated: true });
  assert.strictEqual(el.querySelector(".keep-more").textContent, t.run("KEEP_MORE"));
});

test("keepPanel none state: the one line, no buttons (the block's own Save stays)", () => {
  const t = load();
  const el = t.run("(r) => keepPanel(keepModel(r), {})")({ hosts: [], history: false });
  assert.strictEqual(el.querySelector(".keep-title").textContent, "Keep these websites reachable?");
  assert.strictEqual(el.querySelector(".keep-body").textContent, "This project has not run in a box yet, so there is nothing to keep. A website its box is refused later shows on the session's Access tab with Allow.");
  assert.strictEqual(el.querySelectorAll("button").length, 0);
  assert.strictEqual(el.querySelectorAll("input").length, 0);
  assert.strictEqual(el.querySelector(".keep-risk"), null);
});

test("keepPanel: the editor's ticks survive a redraw", () => {
  const t = load();
  const ticked = t.run("(r) => keepTicked(keepModel(r))")(REPLY);
  assert.deepStrictEqual([...ticked], ["pypi.org"]);
  const draw = () => t.run("(r, h, s) => keepPanel(keepModel(r), h, s)")(REPLY, {}, ticked);
  const a = draw();
  const cb = a.querySelectorAll(".keep-row")[1].querySelector("input");
  cb.checked = true; cb.onchange();
  const b = draw();
  assert.deepStrictEqual(b.querySelectorAll(".keep-row").map((r) => r.querySelector("input").checked), [true, true]);
  assert.deepStrictEqual(buttons(b).map((x) => x.textContent), ["Save with 2 websites", "Save without them"]);
});

test("keepFetch POSTs the draft to the project's keep-hosts route and rejects on a bad answer", async () => {
  const seen = [];
  const t = load({ api: async (p, o) => { seen.push([p, o.method, JSON.parse(o.body)]); assert.strictEqual(o.timeoutMs, 8000, "bounded: Save waits for it"); return seen.length === 1 ? REPLY : null; } });
  const r = await t.run('keepFetch("my proj", { aws_connections: ["s"] })');
  assert.deepStrictEqual(plain(seen[0]), ["/api/profiles/my%20proj/keep-hosts", "POST", { aws_connections: ["s"] }]);
  assert.strictEqual(r.hosts.length, 2);
  await assert.rejects(() => t.run('keepFetch("p", {})'));
  const bad = load({ api: async () => { throw new Error("down"); } });
  await assert.rejects(() => bad.run('keepFetch("p", {})'), /down/);
});

test("keephosts.js globals load in a vm without require", () => {
  const t = load();
  assert.strictEqual(t.run("typeof module + typeof require"), "undefinedundefined");
  for (const n of ["pfBound", "keepTrigger", "keepFetch", "keepModel", "keepMerge", "keepSaveLabel", "keepTicked", "keepPanel"]) assert.strictEqual(t.run("typeof " + n), "function", n);
  for (const n of ["KEEP_TITLE", "KEEP_BODY", "KEEP_RISK", "KEEP_NONE", "KEEP_WITHOUT"]) assert.strictEqual(t.run("typeof " + n), "string", n);
});
