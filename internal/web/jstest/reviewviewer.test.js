"use strict";
// #405 Task 4: the read-only viewer's review mode. reviewviewer.js (the words, the answer-to-view rule, the card and header nodes) is
// run for real; the real ViewerTab class and the real openReviewFile run in a vm against stand-ins for what they reach.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, EvNode } = require("./fakedom.js");
const rv = require("../static/reviewviewer.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const tick = () => new Promise((r) => setImmediate(r));
const HOSTILE = '<img src=x onerror="alert(1)">';
const Q = { profile: "work", branch: "feat-x", base: "main", path: "src/a.go", back: { profile: "work", branch: "feat-x" } };

// --- the words and the rule ----------------------------------------------------------------------------------------

test("the header says exactly what the pane shows: Changes on box/<branch> (<short sha>) vs <base> · <repo>", () => {
  assert.strictEqual(rv.rvHeaderText({ branch: "feat-x", base: "main" }), "Changes on box/feat-x vs main");
  assert.strictEqual(rv.rvHeaderText({ branch: "feat-x", base: "" }), "Changes on box/feat-x vs its base branch", "an unknown base is said, not guessed");
  const at = { tip: "0123abcd", base: "main", profile: "work", repo: "/h/u/proj" };
  assert.strictEqual(rv.rvHeaderText({ branch: "feat-x", base: "" }, at), "Changes on box/feat-x (0123abcd) vs main \u00b7 work", "the answer's base, tip and profile");
  assert.strictEqual(rv.rvHeaderText({ branch: "b", base: "main" }, { tip: "0123abcd", repo: "/h/u/proj/" }), "Changes on box/b (0123abcd) vs main \u00b7 proj", "no profile: the repo folder's base name");
  assert.strictEqual(rv.rvHeaderText({ branch: "b", base: "main", of: "/x/y" }), "Changes on box/b vs main \u00b7 y", "before the answer: what the click knew");
  assert.strictEqual(rv.rvHeaderText({ branch: "b", base: "main" }, { tip: "not hex <b>" }), "Changes on box/b vs main", "a tip that is not a commit id is not shown");
});

test("one tab per (repo, branch, path): two repos with the same branch and path are two tabs", () => {
  const k = (q) => rv.rvKey(q);
  const R = { ...Q, of: "/h/a" };
  assert.strictEqual(k(R), k({ ...R, base: "other", back: 1 }), "base and back are not identity");
  assert.strictEqual(k(R), k({ ...R, profile: "" }), "a flag row clicked before the answer has no profile yet");
  assert.strictEqual(k(R), k({ ...R, profile: "home", record: "r1" }), "the profile and the record are not identity once the repo is known");
  assert.notStrictEqual(k(R), k({ ...R, of: "/h/b" }), "another repo with the same branch and path is another tab");
  assert.notStrictEqual(k(R), k({ ...R, path: "src/b.go" }));
  assert.notStrictEqual(k(R), k({ ...R, branch: "feat-y" }));
  assert.notStrictEqual(k({ branch: "b:c", path: "d", of: "/a" }), k({ branch: "b", path: "c:d", of: "/a" }), "no path can fake another key");
  assert.notStrictEqual(k({ branch: "b", path: "p", of: "/a" }), k({ branch: "b", path: "p", of: "/a" + "\u0000" }), "JSON keeps the parts apart");
  assert.notStrictEqual(k({ branch: "b", path: "p", profile: "x" }), k({ branch: "b", path: "p", profile: "y" }), "no repo known: by profile");
  assert.notStrictEqual(k({ branch: "b", path: "p", record: "r1" }), k({ branch: "b", path: "p", record: "r2" }), "no repo, no profile: by record");
});

test("the file request is by profile and branch, or by record, with the path encoded", () => {
  assert.strictEqual(rv.rvUrl(Q), "/api/clone-review/file?profile=work&branch=feat-x&path=src%2Fa.go");
  assert.strictEqual(rv.rvUrl({ record: "ab12", branch: "x", path: "a b/c&d.go" }), "/api/clone-review/file?record=ab12&path=a%20b%2Fc%26d.go");
});

const ok = (data) => ({ ok: true, status: 200, data });

test("a text answer becomes diff rows, the truncated flag kept", () => {
  const diff = "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,1 +1,2 @@\n a\n+b\n";
  const o = rv.rvOutcome(ok({ kind: "text", diff, truncated: true }));
  assert.strictEqual(o.view, "rows");
  assert.strictEqual(o.truncated, true);
  assert.strictEqual(o.diff, diff);
  assert.deepStrictEqual(o.rows.filter((r) => r.t === "add").map((r) => r.text), ["b"]);
  assert.strictEqual(rv.rvOutcome(ok({ kind: "text", diff, truncated: false })).truncated, false);
});

test("a text answer with no diff is a sentence, not an empty pane", () => {
  const o = rv.rvOutcome(ok({ kind: "text", diff: "", truncated: false }));
  assert.strictEqual(o.view, "msg");
  assert.match(o.text, /no text to show/);
});

test("binary, symlink, gitlink and deleted answers are cards listing only the fields present", () => {
  const bin = rv.rvOutcome(ok({ kind: "binary", size: 1536, sha256: "ab".repeat(32), mode: "100755", exec: true }));
  assert.strictEqual(bin.view, "card");
  assert.deepStrictEqual(bin.card.rows.map((r) => r[0]), ["Type", "Size", "SHA-256", "Exec bit"]);
  assert.strictEqual(bin.card.rows[0][1], "Binary file");
  assert.strictEqual(bin.card.rows[1][1], "1.5 KB (1536 bytes)");
  assert.strictEqual(bin.card.rows[2][1], "ab".repeat(32));
  assert.strictEqual(bin.card.rows[3][1], "Set");
  const plain = rv.rvOutcome(ok({ kind: "binary", size: 3, sha256: "cd", exec: false })).card;
  assert.strictEqual(plain.rows.find((r) => r[0] === "Exec bit")[1], "Not set");
  assert.strictEqual(plain.rows[1][1], "3 bytes");
  const huge = rv.rvOutcome(ok({ kind: "binary", size: 70 << 20, note: "Too large to hash" })).card;
  assert.deepStrictEqual(huge.rows.map((r) => r[0]), ["Type", "Size"], "no sha256, no exec bit: not listed");
  assert.strictEqual(huge.note, "Too large to hash");
  const link = rv.rvOutcome(ok({ kind: "symlink", size: 9, mode: "120000", target: "../x/y" })).card;
  assert.deepStrictEqual(link.rows.map((r) => r[0]), ["Type", "Size", "Link target"]);
  assert.strictEqual(link.rows[2][1], "../x/y");
  const sub = rv.rvOutcome(ok({ kind: "gitlink", mode: "160000", target: "f".repeat(40) })).card;
  assert.deepStrictEqual(sub.rows.map((r) => r[0]), ["Type", "Submodule commit"]);
  const del = rv.rvOutcome(ok({ kind: "deleted" })).card;
  assert.strictEqual(del.title, "Deleted in this branch");
  assert.deepStrictEqual(del.rows, []);
});

test("a failed request is a sentence naming it, never the server's text, never blank", () => {
  const f = (status, data) => rv.rvOutcome({ ok: false, status, data });
  assert.match(f(0, null).text, /Could not reach the server/);
  assert.match(f(404, { error: "SECRET server words" }).text, /not among the branch's changes/);
  assert.match(f(409, null).text, /not a private copy/);
  assert.match(f(503, null).text, /unavailable/);
  assert.match(f(500, { error: "SECRET" }).text, /HTTP 500/);
  for (const s of [0, 404, 409, 500, 503]) {
    const o = f(s, { error: "SECRET server words" });
    assert.strictEqual(o.view, "msg");
    assert.strictEqual(o.cls, "err");
    assert.ok(!o.text.includes("SECRET"));
  }
  assert.strictEqual(rv.rvOutcome(ok({ kind: "weird" })).view, "msg", "an unknown kind is not painted as a file");
  assert.strictEqual(rv.rvOutcome(ok(null)).view, "msg");
});

// --- the nodes ----------------------------------------------------------------------------------------------------

function nodes() {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  return { doc, make: (src) => {
    const ctx = vm.createContext({ document: doc, JSON, humanBytes: undefined });
    new vm.Script(read("invisiblechars.js"), { filename: "invisiblechars.js" }).runInContext(ctx);
    new vm.Script(src || read("reviewviewer.js"), { filename: "reviewviewer.js" }).runInContext(ctx);
    return ctx;
  } };
}
const walk = (n, out = []) => { out.push(n); n.children.forEach((c) => walk(c, out)); return out; };

test("the card shows the box's strings as text and nothing else", () => {
  const ctx = nodes().make();
  const card = ctx.rvCardNode(ctx.rvOutcome(ok({ kind: "symlink", size: 4, target: HOSTILE })).card);
  const all = walk(card);
  assert.ok(all.every((n) => ["div", "dl", "dt", "dd", "p"].includes(n.tag)), "only the elements the builder makes: " + all.map((n) => n.tag).join(","));
  assert.ok(all.every((n) => Object.keys(n.attrs).length === 0), "no attribute carries a box string");
  assert.ok(card.textContent.includes(HOSTILE));
  assert.strictEqual(card.querySelector(".rv-code").textContent, HOSTILE);
  assert.strictEqual(card.querySelector(".rv-card-title").textContent, "A symbolic link, no text diff to show");
});

test("the header node: the title, and the cut-short note only when the diff was cut", () => {
  const ctx = nodes().make();
  const bar = ctx.rvHeaderNode({ branch: "b", base: "main" }, false);
  assert.strictEqual(bar.querySelector(".vd-title").textContent, "Changes on box/b vs main");
  assert.strictEqual(bar.querySelector(".vd-trunc"), null);
  assert.strictEqual(ctx.rvHeaderNode({ branch: "b", base: "main" }, true).querySelector(".vd-trunc").textContent, "Diff cut at 2 MiB: only the start is shown");
  assert.strictEqual(ctx.rvHeaderNode({ branch: HOSTILE, base: HOSTILE }, false).querySelector(".vd-title").textContent, "Changes on box/" + HOSTILE + " vs " + HOSTILE);
});

test("the header node names the tip and the repo, and warns once when the diff holds invisible characters", () => {
  const ctx = nodes().make();
  const at = { tip: "0123abcd", base: "main", profile: "", repo: "/h/proj" };
  const bar = ctx.rvHeaderNode({ branch: "b", base: "" }, false, at, 0);
  assert.strictEqual(bar.querySelector(".vd-title").textContent, "Changes on box/b (0123abcd) vs main \u00b7 proj");
  assert.strictEqual(bar.querySelector(".vd-warn"), null, "no warning for a clean diff");
  const w = ctx.rvHeaderNode({ branch: "b", base: "" }, false, at, 3).querySelectorAll(".vd-warn");
  assert.strictEqual(w.length, 1, "one line");
  assert.strictEqual(w[0].textContent, "This file has 3 invisible or direction-changing characters, shown as <U+\u2026>. Agents still read them.");
  const bad = ctx.rvHeaderNode({ branch: "b\u202Ec", base: "main" }, false, { repo: "/h/p\u200Bq" }, 0);
  assert.strictEqual(bad.querySelector(".vd-title").textContent, "Changes on box/b<U+202E>c vs main \u00b7 p<U+200B>q", "the names in the header are marked too");
});

test("rvOutcome carries where the answer was read and how many invisible characters the diff holds", () => {
  const d = { kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+b\u202Ec\u{E0041}\n", truncated: false, repo: "/h/r", profile: "p", base: "main", tip: "0123abcd" };
  const o = rv.rvOutcome(ok(d));
  assert.deepStrictEqual(o.at, { repo: "/h/r", profile: "p", base: "main", tip: "0123abcd" });
  assert.strictEqual(o.invisible, 2);
  assert.deepStrictEqual(rv.rvOutcome(ok({ kind: "deleted" })).at, { repo: "", profile: "", base: "", tip: "" }, "what it did not say is empty");
  assert.strictEqual(rv.rvOutcome(ok({ kind: "text", diff: "@@ -1,1 +1,1 @@\n a\n", truncated: false })).invisible, 0);
});

test("the review toolbar is a Back to review button and the path, and no edit, copy, download or follow control", () => {
  const ctx = nodes().make();
  let backs = 0;
  const v = { review: Q, path: "src/a.go", statusText: "", backToReview() { backs++; } };
  const tb = ctx.buildReviewToolbar(v);
  const btns = tb.el.querySelectorAll("button");
  assert.deepStrictEqual(btns.map((b) => b.textContent), ["Back to review"]);
  btns[0].click();
  assert.strictEqual(backs, 1);
  assert.strictEqual(tb.el.querySelector(".vt-path").textContent, "src/a.go");
  assert.strictEqual(tb.el.querySelector(".vt-path").attrs.title, undefined, "the path is not copied into an attribute");
  v.statusText = "loading…";
  tb.paint();
  assert.strictEqual(tb.el.querySelector(".vt-status").textContent, "· loading…");
  assert.doesNotThrow(() => tb.closeMenus());
  const none = ctx.buildReviewToolbar({ review: { ...Q, back: undefined }, path: "x", statusText: "" });
  assert.strictEqual(none.el.querySelectorAll("button").length, 0, "no way back to give: no button");
});

// --- the real ViewerTab in review mode ----------------------------------------------------------------------------

function tabPage() {
  const doc = { activeElement: null };
  doc.createElement = (t) => { const n = new EvNode(t, doc); n.style.setProperty = (k, v) => { n.style[k] = v; }; return n; };
  doc.createDocumentFragment = () => new Node("frag", doc);
  doc.createTextNode = (t) => { const n = new Node("#text", doc); n.own = String(t); return n; };
  const log = { reads: [], backs: [], toasts: [], builtToolbar: 0 };
  const state = { res: ok({ kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+b\n", truncated: false }), gate: null };
  const ctx = vm.createContext({
    document: doc, window: { addEventListener() {} }, console, Array, Object, Set, Map, Math, Number, JSON, String, Promise, Date,
    requestAnimationFrame: (f) => f(), setInterval: () => 1, clearInterval() {},
    normalizePath: (p) => "NORMALIZED:" + p,
    clampScroll: (v) => (Number.isFinite(v) && v > 0 ? Math.floor(v) : 0),
    extOf: (p) => { const b = String(p).split("/").pop(); const i = b.lastIndexOf("."); return i < 0 ? "" : b.slice(i + 1).toLowerCase(); },
    IMAGE_EXTS: new Set(["png", "svg"]),
    markLayoutUnsaved() {},
    showToast: (m) => log.toasts.push(m),
    ViewerFind: class { constructor() { this.el = new EvNode("div", doc); this.isOpen = false; } refresh() {} close() {} },
    buildViewerToolbar: () => { log.builtToolbar++; return { el: new Node("div", doc), paint() {}, closeMenus() {} }; },
    fsRead: async (p, url) => { log.reads.push([p, url]); if (state.gate) await state.gate; return state.res; },
    openHandback: (sel) => log.backs.push(sel),
    boxFileURL: () => { throw new Error("a review reads no box file"); },
    viewerPrefs: { getWrap: () => false },
  });
  for (const f of ["viewerlines.js", "viewerdiff.js", "invisiblechars.js", "reviewviewer.js", "viewer-tab.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  vm.runInContext("this.ViewerTab = ViewerTab;", ctx);
  return { ctx, doc, log, state };
}

test("a review tab keys by branch and path, reads nothing from disk, and is not an image or a Changes tab", async () => {
  const p = tabPage();
  const q = { ...Q, path: "logo.png" };
  const t = new p.ctx.ViewerTab("logo.png", { review: q });
  assert.strictEqual(t.id, p.ctx.rvKey(q));
  assert.strictEqual(t.path, "logo.png", "a repo path is not normalised as a host path");
  assert.strictEqual(t.kind, "viewer");
  assert.strictEqual(t.isImage, false, "a .png in a branch is a diff or a card, never an <img> of a host file");
  assert.strictEqual(t.box, "");
  assert.strictEqual(p.log.builtToolbar, 0, "not the file toolbar");
  assert.strictEqual(t.zoomVar, "--fs-code");
  await tick();
  assert.deepStrictEqual(p.log.reads, [[undefined, "/api/clone-review/file?profile=work&branch=feat-x&path=logo.png"]], "one request, to the review endpoint");
});

test("a text answer paints the header and the diff rows through the viewer's own diff rendering", async () => {
  const p = tabPage();
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-title").textContent, "Changes on box/feat-x vs main \u00b7 work");
  assert.strictEqual(t.content.querySelectorAll(".vl").length, 3, "hunk, context, added");
  assert.strictEqual(t.content.querySelectorAll(".vd-add").length, 1);
  assert.strictEqual(t.statusText, "");
  assert.strictEqual(t.hasLines, true);
});

test("a cut diff says so in the header", async () => {
  const p = tabPage();
  p.state.res = ok({ kind: "text", diff: "@@ -1,1 +1,1 @@\n a\n", truncated: true });
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-trunc").textContent, "Diff cut at 2 MiB: only the start is shown");
});

test("binary, symlink, gitlink and deleted answers paint the card under the header", async () => {
  const p = tabPage();
  p.state.res = ok({ kind: "binary", size: 10, sha256: "ab", exec: false });
  const t = new p.ctx.ViewerTab("bin/x", { review: Q });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-title").textContent, "Changes on box/feat-x vs main \u00b7 work");
  assert.strictEqual(t.content.querySelector(".rv-card-title").textContent, "Binary file, no text diff to show");
  assert.deepStrictEqual(t.content.querySelectorAll(".rv-fact-k").map((n) => n.textContent), ["Type", "Size", "SHA-256", "Exec bit"]);
  assert.strictEqual(t.copyRefusal, "binary");
  p.state.res = ok({ kind: "deleted" });
  const d = new p.ctx.ViewerTab("gone.go", { review: Q });
  await tick();
  assert.strictEqual(d.content.querySelector(".rv-card-title").textContent, "Deleted in this branch");
});

test("an error shows the header and a sentence, and Reload tries again", async () => {
  const p = tabPage();
  p.state.res = { ok: false, status: 404, data: null };
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  assert.match(t.content.querySelector(".viewer-msg").textContent, /not among the branch's changes/);
  assert.ok(t.content.querySelector(".vd-title"));
  p.state.res = ok({ kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+b\n", truncated: false });
  await t.reload();
  assert.strictEqual(t.content.querySelectorAll(".vl").length, 3);
  assert.strictEqual(p.log.reads.length, 2);
});

test("an older answer never paints over a newer one", async () => {
  const p = tabPage();
  let release;
  p.state.gate = new Promise((r) => { release = r; });
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  p.state.gate = null;
  p.state.res = ok({ kind: "deleted" });
  await t.reload();
  assert.ok(t.content.querySelector(".rv-card-title"));
  release();
  await tick();
  assert.ok(t.content.querySelector(".rv-card-title"), "the slow first read was dropped");
  assert.strictEqual(t.content.querySelectorAll(".vl").length, 0);
});

test("a review tab cannot be edited, switched to Changes, downloaded or followed", async () => {
  const p = tabPage();
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  p.ctx.downloadPath = () => { throw new Error("download"); };
  assert.strictEqual(t.showChanges(), false);
  assert.strictEqual(t.changes, false);
  assert.doesNotThrow(() => { t.enterEdit(); t.download(); t.toggleAuto(); });
  assert.strictEqual(t.editing, false);
  assert.strictEqual(t.auto, false);
});

test("Back to review reopens the panel at the selection the click came from", async () => {
  const p = tabPage();
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  t.backToReview();
  assert.deepStrictEqual(p.log.backs, [{ profile: "work", branch: "feat-x" }]);
  const r = new p.ctx.ViewerTab("src/a.go", { review: { ...Q, back: "a".repeat(32) } });
  r.backToReview();
  assert.strictEqual(p.log.backs[1], "a".repeat(32), "a record opens by its id");
});

test("a hostile path and branch reach the pane as text only", async () => {
  const p = tabPage();
  const q = { profile: "work", branch: HOSTILE, base: HOSTILE, path: HOSTILE + ".go" };
  const t = new p.ctx.ViewerTab(q.path, { review: q });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-title").textContent, "Changes on box/" + HOSTILE + " vs " + HOSTILE + " \u00b7 work");
  assert.ok(!/innerHTML/.test(read("reviewviewer.js").replace(/\/\/.*$/gm, "")), "reviewviewer.js never uses innerHTML");
  assert.strictEqual(t.name.includes("<"), true, "the tab name is a string given to textContent by the strip");
});

test("hostile text inside a diff body is rendered as text: every code cell holds it escaped, no tag survives", async () => {
  const p = tabPage();
  const diff = "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@ " + HOSTILE + "\n " + HOSTILE + "\n-" + HOSTILE + "\n+<script>alert(1)</script>\n";
  p.state.res = ok({ kind: "text", diff, truncated: false });
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  const cells = t.content.querySelectorAll(".vl-c").map((n) => n.innerHTML);
  assert.ok(cells.length >= 3, "the hostile rows were drawn");
  for (const h of cells) assert.ok(!/<(img|script)/i.test(h), "no tag in a code cell: " + h);
  assert.ok(cells.some((h) => h.includes("&lt;img src=x onerror=&quot;alert(1)&quot;&gt;") || h.includes("&lt;img src=x onerror=\"alert(1)\"&gt;")), "the markup is shown as its own characters");
  assert.ok(cells.some((h) => h.includes("&lt;script&gt;alert(1)&lt;/script&gt;")));
  for (const tag of ["img", "script"]) assert.strictEqual(t.content.querySelectorAll(tag).length, 0, "no <" + tag + "> element");
  assert.strictEqual(t.content.querySelectorAll(".vd-title")[0].textContent.includes("<"), false);
});

test("a layout snapshot never stores a review tab (it would come back as a host file at that path)", () => {
  const layoutSrc = read("layout.js");
  const i = layoutSrc.indexOf("function storedTab(t)");
  const body = layoutSrc.slice(i, layoutSrc.indexOf("\n}\n", i) + 2);
  const ctx = vm.createContext({ clampScroll: (v) => v || 0, savedScroll: () => 0 });
  const j = layoutSrc.indexOf("function isPickPath(p)"); // storedTab drops a list-of-files tab through it
  const pickFn = layoutSrc.slice(j, layoutSrc.indexOf("\n}\n", j) + 2);
  vm.runInContext(pickFn + body + "\nthis.storedTab = storedTab;", ctx);
  assert.strictEqual(ctx.storedTab({ kind: "viewer", path: "src/a.go", review: Q }), null);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(ctx.storedTab({ kind: "viewer", path: "/a/b.go" }))), { path: "/a/b.go", scroll: 0 });
});

// --- openReviewFile -----------------------------------------------------------------------------------------------

function openerPage(over) {
  const log = { built: [], screens: [], dialogs: [], closed: [], activated: [], focused: [], chips: 0, grids: 0, held: 0, readers: 0, loads: 0 };
  const cells = [];
  const mk = () => ({ tabs: [], addTab(t) { this.tabs.push(t); }, activate(t) { log.activated.push(t); } });
  const cell = mk();
  cells.push(cell);
  const ctxKey = (q) => (over && over.rvKey ? over.rvKey(q) : "view:review:" + q.path);
  class ViewerTab {
    constructor(path, opts) { this.kind = "viewer"; this.path = path; this.review = opts.review; this.id = ctxKey(opts.review); log.built.push([path, opts]); }
    focusReader() { log.readers++; }
    load() { log.loads++; }
  }
  const ctx = vm.createContext(Object.assign({
    cells, ViewerTab, rvKey: (q) => "view:review:" + q.path, rvHeaderText: () => "",
    focusedCellOrCreate: () => cell, setFocusedCell: (c) => log.focused.push(c), renderGrid: () => { log.grids++; },
    closeDialogFromUI: (id) => log.dialogs.push(id), closeDialog: (id) => log.closed.push(id), closePageHolds: () => false,
    mobileActive: () => false, setMobileScreen: (s) => log.screens.push(s), renderMobileChips: () => { log.chips++; },
    window: { innerWidth: 1280 },
  }, over || {}));
  const text = read("tabs.js");
  const i = text.search(/^function openReviewFile\(/m);
  assert.ok(i >= 0, "tabs.js has openReviewFile");
  vm.runInContext(text.slice(i, text.indexOf("\n}\n", i) + 2) + "\nthis.openReviewFile = openReviewFile;", ctx);
  return { ctx, log, cell, cells };
}

test("openReviewFile opens a review ViewerTab in the focused pane on desktop, closes the panel and takes the keyboard", () => {
  const p = openerPage();
  p.ctx.openReviewFile(Q);
  assert.strictEqual(p.log.built.length, 1);
  assert.strictEqual(p.log.built[0][0], "src/a.go");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.log.built[0][1])), { review: Q });
  assert.strictEqual(p.cell.tabs.length, 1);
  assert.deepStrictEqual(p.log.dialogs, ["handback-modal"]);
  assert.strictEqual(p.log.grids, 1);
  assert.strictEqual(p.log.readers, 1);
  assert.deepStrictEqual(p.log.screens, [], "no phone screen on desktop");
});

test("openReviewFile on a phone switches to the Terminal screen like openFile and repaints the chips", () => {
  const p = openerPage({ mobileActive: () => true });
  p.ctx.openReviewFile(Q);
  assert.deepStrictEqual(p.log.screens, ["terminal"]);
  assert.strictEqual(p.log.chips, 1);
  assert.strictEqual(p.cell.tabs.length, 1);
});

// The phone's Settings is a modal in the top layer: a viewer tab opened behind it is never seen. It closes first (its form
// stays as it is: closing a dialog does not reset the profile editor), the desktop page is closePageHolds' business.
test("openReviewFile on a phone closes the Settings modal so the viewer is on screen; desktop does not touch it", () => {
  const p = openerPage({ mobileActive: () => true });
  p.ctx.openReviewFile(Q);
  assert.deepStrictEqual(p.log.closed, ["settings-modal"]);
  assert.strictEqual(p.cell.tabs.length, 1);
  assert.deepStrictEqual(p.log.screens, ["terminal"]);
  const d = openerPage();
  d.ctx.openReviewFile(Q);
  assert.deepStrictEqual(d.log.closed, [], "a desktop page is closed by closePageHolds, not here");
});

test("a second click on the same branch and path focuses the open tab and keeps its way back current", () => {
  const p = openerPage();
  p.ctx.openReviewFile(Q);
  p.ctx.openReviewFile({ ...Q, back: "rec1" });
  assert.strictEqual(p.log.built.length, 1, "no second tab");
  assert.strictEqual(p.log.activated.length, 1);
  assert.strictEqual(p.cell.tabs[0].review.back, "rec1");
  assert.strictEqual(p.log.readers, 2);
  p.ctx.openReviewFile({ ...Q, path: "src/b.go" });
  assert.strictEqual(p.log.built.length, 2, "another path is another tab");
});

test("a second click reads the file again: a branch that moved shows its new diff, not the one the tab holds", () => {
  const p = openerPage();
  p.ctx.openReviewFile(Q);
  assert.strictEqual(p.log.loads, 0, "a new tab loads itself");
  const again = { ...Q, base: "main2" };
  p.ctx.openReviewFile(again);
  assert.strictEqual(p.log.loads, 1, "a reused tab is told to read again");
  assert.strictEqual(p.cell.tabs[0].review, again, "and it holds the new click's selection");
  p.ctx.openReviewFile(again);
  assert.strictEqual(p.log.loads, 2, "every open, not only the first reuse");
  assert.strictEqual(p.log.built.length, 1);
});

test("two repos with the same branch and the same path open two tabs, each read again on its next open", () => {
  const realKey = (q) => rv.rvKey(q);
  const p = openerPage({ rvKey: realKey });
  const A = { ...Q, profile: "a", of: "/h/a" };
  const B = { ...Q, profile: "b", of: "/h/b" };
  p.ctx.openReviewFile(A);
  p.ctx.openReviewFile(B);
  assert.strictEqual(p.log.built.length, 2, "repo B's CLAUDE.md is not repo A's tab");
  assert.strictEqual(p.log.loads, 0);
  p.ctx.openReviewFile(B);
  assert.strictEqual(p.log.built.length, 2);
  assert.strictEqual(p.log.loads, 1);
  assert.strictEqual(p.cell.tabs[0].review.of, "/h/a", "tab A still holds repo A");
  assert.strictEqual(p.cell.tabs[1].review.of, "/h/b");
});

test("openReviewFile with a full-page screen open waits for it to close, and does nothing without a branch and path", () => {
  const held = [];
  const p = openerPage({ closePageHolds: (again) => { held.push(again); return held.length === 1; } });
  p.ctx.openReviewFile(Q);
  assert.strictEqual(p.log.built.length, 0, "nothing opens behind a page the user kept");
  held[0]();
  assert.strictEqual(p.log.built.length, 1, "opened once the page is shut");
  const q = openerPage();
  q.ctx.openReviewFile({ branch: "", path: "x" });
  q.ctx.openReviewFile({ branch: "b", path: "" });
  q.ctx.openReviewFile(null);
  assert.strictEqual(q.log.built.length, 0);
});

test("the script is loaded after viewerdiff.js and before viewer-tab.js uses it", () => {
  const html = read("index.html");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("reviewviewer.js") > at("viewerdiff.js"), "after viewerdiff.js, whose parseUnifiedDiff it uses");
  assert.strictEqual(html.split('src="/reviewviewer.js"').length, 2, "once");
});

// --- the viewer tab: where it was read, a re-read, invisible characters -----------------------------------------------------

test("the tab's header names the tip and the repo the answer said it read; a re-open reads again and renames it", async () => {
  const p = tabPage();
  p.state.res = ok({ kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+b\n", truncated: false, repo: "/h/a", profile: "work", base: "main", tip: "aaaa1111" });
  const t = new p.ctx.ViewerTab("src/a.go", { review: { ...Q, of: "/h/a" } });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-title").textContent, "Changes on box/feat-x (aaaa1111) vs main \u00b7 work");
  // The box came home again: the branch has a new tip. The same click reads the file again.
  p.state.res = ok({ kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+c\n", truncated: false, repo: "/h/a", profile: "work", base: "main", tip: "bbbb2222" });
  t.review = { ...Q, of: "/h/a", back: "r2" };
  await t.load();
  assert.strictEqual(p.log.reads.length, 2, "the endpoint was read again");
  assert.strictEqual(t.content.querySelector(".vd-title").textContent, "Changes on box/feat-x (bbbb2222) vs main \u00b7 work");
  assert.ok(t.content.querySelectorAll(".vl-c").some((n) => n.innerHTML.includes("c")), "the new diff is on show");
});

test("a diff line with invisible or direction-changing characters is drawn with visible markers and the header warns once", async () => {
  const p = tabPage();
  const diff = "@@ -1,2 +1,3 @@\n plain\n+ignore\u202E previous\u{E0041}\u200B\n+ok line\n";
  p.state.res = ok({ kind: "text", diff, truncated: false });
  const t = new p.ctx.ViewerTab("CLAUDE.md", { review: Q });
  await tick();
  const warn = t.content.querySelectorAll(".vd-warn");
  assert.strictEqual(warn.length, 1);
  assert.strictEqual(warn[0].textContent, "This file has 3 invisible or direction-changing characters, shown as <U+\u2026>. Agents still read them.");
  const rows = t.content.querySelectorAll(".vl");
  const marked = rows.find((r) => r.querySelector(".vl-c").textContent.includes("<U+"));
  assert.ok(marked, "the line is on show");
  const code = marked.querySelector(".vl-c");
  assert.strictEqual(code.textContent, "ignore<U+202E> previous<U+E0041><U+200B>", "textContent shows each character as a marker");
  assert.deepStrictEqual(code.querySelectorAll(".inv-mark").map((n) => n.textContent), ["<U+202E>", "<U+E0041>", "<U+200B>"]);
  assert.ok(!/[\u202E\u200B\u{E0041}]/u.test(code.textContent), "the characters themselves are not in the cell");
  const ok2 = rows.find((r) => r.querySelector(".vl-c").innerHTML === "ok line");
  assert.ok(ok2 && !ok2.querySelector(".inv-mark"), "a line without any is drawn as before, through the highlighter's html");
});

test("a diff with no invisible characters has no warning", async () => {
  const p = tabPage();
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  assert.strictEqual(t.content.querySelector(".vd-warn"), null);
});

test("a re-read of a clean file after one with invisible characters drops the warning", async () => {
  const p = tabPage();
  p.state.res = ok({ kind: "text", diff: "@@ -1,1 +1,2 @@\n a\n+b\u200B\n", truncated: false });
  const t = new p.ctx.ViewerTab("src/a.go", { review: Q });
  await tick();
  assert.ok(t.content.querySelector(".vd-warn"));
  p.state.res = ok({ kind: "deleted" });
  await t.load();
  assert.strictEqual(t.content.querySelector(".vd-warn"), null);
});

test("the path in the toolbar and the tab's name show invisible characters as markers", () => {
  const p = tabPage();
  const evil = "docs/CLAUDE\u202E.md";
  const t = new p.ctx.ViewerTab(evil, { review: { ...Q, path: evil } });
  assert.strictEqual(t.name, "review \u00b7 CLAUDE<U+202E>.md");
  assert.strictEqual(t.toolbar.querySelector(".viewer-path").textContent, "docs/CLAUDE<U+202E>.md");
});
