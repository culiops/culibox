"use strict";
// apprunuse.js (1skill slice 2, task 5): [Use this], [Undo] and [Look again] under a finding's words on the run page, and "Changed by you".
// Driven through the run page itself (apprunOpen, then clicks), in a vm context with NO require, against the JSON of the routes.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");

// An element as the run page touches one. textContent is the only way text gets in; markup throws. As in a browser, the keyboard is lost
// when the element that had it is taken off the page, and a disabled button does not take it.
class Node {
  constructor(tag, doc) {
    this.tag = tag; this.doc = doc; this.className = ""; this.children = []; this.parentNode = null; this.own = ""; this.dataset = {};
    this.attrs = {}; this.disabled = false; this.open = false;
  }
  get localName() { return this.tag; }
  get textContent() { return this.own + this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.drop(); this.own = String(v); }
  set innerHTML(v) { throw new Error("innerHTML written"); }
  set outerHTML(v) { throw new Error("outerHTML written"); }
  insertAdjacentHTML() { throw new Error("insertAdjacentHTML called"); }
  setAttribute(n, v) { this.attrs[n] = String(v); }
  getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; }
  addEventListener() {}
  drop() {
    for (const c of this.children) if (typeof c !== "string") { if (c.contains(this.doc.activeElement)) this.doc.activeElement = this.doc.body; c.parentNode = null; }
    this.children = [];
    this.own = "";
  }
  append(...cs) { for (const c of cs) { const n = typeof c === "string" ? Object.assign(new Node("#text", this.doc), { own: c }) : c; n.parentNode = this; this.children.push(n); } }
  replaceChildren(...cs) { this.drop(); this.append(...cs); }
  contains(n) { for (let x = n; x; x = x.parentNode) if (x === this) return true; return false; }
  focus() { if (!this.disabled) this.doc.activeElement = this; }
  click() { if (!this.disabled && this.onclick) this.onclick({ target: this }); } // aria-disabled does not stop a press, as in a browser
  showModal() { this.open = true; }
  all(pred, out = []) { for (const c of this.children) { if (pred(c)) out.push(c); c.all(pred, out); } return out; }
}

const byCls = (root, cls) => root.all((n) => n.className.split(/\s+/).includes(cls));
const texts = (root, cls) => byCls(root, cls).map((n) => n.textContent);
const buttons = (root) => root.all((n) => n.tag === "button");
const labels = (root) => buttons(root).map((n) => n.textContent);
const btn = (root, label) => buttons(root).find((n) => n.textContent === label);
const tick = async (n) => { for (let i = 0; i < (n || 8); i++) await new Promise((r) => setImmediate(r)); };
const plain = (v) => JSON.parse(JSON.stringify(v));

const APP = "/api/projects/infra-prod/apps/skill-review";
const RUN = "fedcba9876543210";
const OTHER = "0123456789abcdef";
const OPTIONS = [{ id: "used", label: "Used it" }, { id: "no", label: "Not useful" }, { id: "later", label: "Later" }];
const EDIT = () => ({ target: "release-notes", changes: [{ old: "Otherwise wait.", new: "Fix it on the spot." }], lines: ["Seen in: 2 runs"], warn: "Removes a line." });
const FINDING = (id, use, over) => Object.assign({ id, group: "release-notes", title: "title " + id, options: OPTIONS, answer: null, needs_you: true, edit: EDIT() },
  use ? { use } : {}, over);
const CAN = () => ({ state: "can", place: "~/work/.claude/skills/release-notes" });
const USED = () => ({ state: "used", place: "~/work/.claude/skills/release-notes", change_id: "c1" });
const CHANGE = (over) => Object.assign({ id: "c1", finding_id: "a", skill: "release-notes", place: "~/work/.claude/skills/release-notes",
  at: "2026-12-29T09:00:00+07:00", can_undo: true, why: "" }, over);
// DONE: the finding as the server has it once its words are in the skill.
const DONE = (id, change) => FINDING(id, Object.assign(USED(), change ? { change_id: change } : {}),
  { answer: { answer: "used", at: "2026-12-29T02:00:00Z" }, needs_you: false });
const refused = (code, message, status) => Object.assign(new Error(message || "server words"), { status: status || 409, code });

// page: the run page open on an ended run. o.findings and o.changes are what the server holds (a test changes box.findings and box.changes,
// or box.post does); o.post(path, body) answers a POST (a value, a promise, or a throw); o.get(path) may answer a GET instead.
async function page(o) {
  const doc = {};
  doc.body = new Node("body", doc);
  doc.activeElement = doc.body;
  const els = {};
  for (const [id, tag] of [["app-runs-page", "dialog"], ["apprun-title", "h1"], ["apprun-desc", "p"], ["apprun-body", "div"], ["apprun-back", "button"]]) {
    els[id] = new Node(tag, doc);
  }
  Object.assign(doc, { createElement: (t) => new Node(t, doc), getElementById: (id) => els[id] || null, hidden: false, addEventListener() {} });
  const box = {
    document: doc, console: { log() {}, warn() {}, error() {} }, copied: [], gets: [], posts: [], sent: [],
    findings: (o && o.findings) || [], changes: (o && o.changes) || [], post: (o && o.post) || null, get: (o && o.get) || null,
    copyText: (text, done) => { box.copied.push(text); done(true); },
    setTimeout: () => 1, clearTimeout: () => {},
    openDialog: (id) => { els[id].open = true; },
    currentPage: () => "app-runs-page",
    api: async (p, opt) => {
      if (opt && opt.method === "POST") {
        const body = JSON.parse(opt.body);
        box.posts.push([p, body]);
        box.sent.push(opt);
        assert.strictEqual(opt.credentials, "same-origin");
        assert.strictEqual(opt.headers["Content-Type"], "application/json");
        return box.post ? box.post(p, body) : {};
      }
      box.gets.push(p);
      if (box.get) { const v = box.get(p); if (v !== undefined) return v; }
      if (p === APP) return { app: { app: "skill-review", project: "infra-prod", state: "approved", problems: [] } };
      if (p === APP + "/skill-changes") return plain({ changes: box.changes });
      const run = [RUN, OTHER].find((id) => p === APP + "/runs/" + id || p === APP + "/runs/" + id + "/findings");
      if (run && p.endsWith("/findings")) return plain({ findings: box.findings });
      if (run) return { run: { id: run, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" }, steps: [], map: [], has_report: false };
      if (p.startsWith(APP + "/runs?")) return { runs: [] };
      throw new Error("unexpected GET " + p);
    },
  };
  const ctx = vm.createContext(box);
  for (const f of ["appsmodel.js", "apprunmodel.js", "apprunedit.js", "apprunuse.js", "apprun.js"]) new vm.Script(read(f), { filename: f }).runInContext(ctx);
  const run = (code) => new vm.Script(code).runInContext(ctx);
  ctx.apprunOpen({ project: "infra-prod", app: "skill-review" }, RUN);
  await tick();
  const body = els["apprun-body"];
  return {
    box, doc, body, run,
    row: (i) => byCls(body, "apprun-finding")[i || 0],
    edit: (i) => byCls(body, "apprun-edit")[i || 0],
    changes: () => byCls(body, "apprun-use-change"),
    reads: () => box.gets.filter((p) => p.endsWith("/findings")).length,
    focused: () => doc.activeElement,
  };
}
const answers = (t, i) => byCls(t.row(i), "apprun-finding-btns").flatMap(labels);
const errs = (root) => byCls(root, "apprun-err").map((n) => { assert.strictEqual(n.getAttribute("role"), "alert"); return n.textContent; });
// after: the edit block from the warn on: what stands there, in order.
const fromWarn = (edit) => {
  const at = edit.children.findIndex((n) => n.className.includes("apprun-edit-warn"));
  return edit.children.slice(at).map((n) => [n.tag, n.textContent]);
};
const deferred = () => { let ok, no; const p = new Promise((a, b) => { ok = a; no = b; }); return { p, ok, no }; };

// --- the four states ----------------------------------------------------------------------------------------------------------------------

test("can: [Use this] right below the warning, where it writes under it, no Copy and no Used it", async () => {
  const t = await page({ findings: [FINDING("a", CAN())] });
  assert.deepStrictEqual(fromWarn(t.edit()), [["p", "Removes a line."], ["button", "Use this"], ["p", "Writes to ~/work/.claude/skills/release-notes"]]);
  assert.deepStrictEqual(labels(t.edit()), ["Use this"]);
  assert.deepStrictEqual(answers(t), ["Not useful", "Later"]);
  assert.deepStrictEqual(texts(t.edit(), "apprun-edit-text"), ["Otherwise wait.", "Fix it on the spot."]);
});

test("used: the day it went in and [Undo] below the warning, and no answers", async () => {
  const t = await page({ findings: [FINDING("a", USED(), { answer: { answer: "used", at: "2026-12-29T02:00:00Z" } })], changes: [CHANGE()] });
  assert.deepStrictEqual(fromWarn(t.edit()), [["p", "Removes a line."], ["button", "Undo"]]);
  assert.ok(t.edit().textContent.includes("In the skill since 29 Dec."), t.edit().textContent);
  assert.deepStrictEqual(labels(t.row()), ["Undo"]);
});

test("used: the day is the change's, else the used answer's, in host time; with neither it is just said to be in", async () => {
  const said = async (answer, changes) => {
    const t = await page({ findings: [FINDING("a", USED(), { answer })], changes });
    return texts(t.edit(), "apprun-use-note")[0];
  };
  // The change entry with the same id wins over the answer.
  assert.strictEqual(await said({ answer: "used", at: "2026-12-30T02:00:00Z" }, [CHANGE({ at: "2026-12-27T09:00:00+07:00" })]), "In the skill since 27 Dec.");
  // No entry with that id: the answer's time, which the server writes in UTC: 20:00 UTC on the 27th is the 28th where the host is (+07:00).
  assert.strictEqual(await said({ answer: "used", at: "2026-12-27T20:00:00Z" }, [CHANGE({ id: "other", at: "2026-12-01T09:00:00+07:00" })]), "In the skill since 28 Dec.");
  assert.strictEqual(await said(null, []), "In the skill.");
  assert.strictEqual(await said({ answer: "later", at: "2026-12-27T02:00:00Z" }, []), "In the skill.", "another answer's time is not the day it went in");
  assert.strictEqual(await said({ answer: "used", at: "soon" }, []), "In the skill.");
});

test("used with no change id: no button at all, and no Copy in its place", async () => {
  const t = await page({ findings: [FINDING("a", { state: "used" })] });
  assert.deepStrictEqual(labels(t.row()), []);
  assert.deepStrictEqual(fromWarn(t.edit()), [["p", "Removes a line."]]);
});

test("changed: it says so above the warning, [Look again] below it, and what that does; the answers stay", async () => {
  const t = await page({ findings: [FINDING("a", { state: "changed", why: "The skill changed since this report." })] });
  assert.deepStrictEqual(fromWarn(t.edit()), [["p", "Removes a line."], ["button", "Look again"], ["p", "Starts one run."]]);
  assert.deepStrictEqual(texts(t.edit(), "apprun-use-note"), ["The skill changed since this report.", "Starts one run."]);
  assert.deepStrictEqual(answers(t), ["Used it", "Not useful", "Later"]);
});

test("copy: Copy as today, warning first, with why under it when there is one", async () => {
  const why = "This skill is in two places with the same text.";
  const t = await page({ findings: [FINDING("a", { state: "copy", why }), FINDING("b", { state: "copy", why: "" })] });
  assert.deepStrictEqual(fromWarn(t.edit(0)), [["p", "Removes a line."], ["button", "Copy"], ["p", why]]);
  assert.deepStrictEqual(fromWarn(t.edit(1)), [["p", "Removes a line."], ["button", "Copy"]]);
  assert.deepStrictEqual(answers(t, 0), ["Used it", "Not useful", "Later"]);
  btn(t.edit(0), "Copy").click();
  assert.strictEqual(t.box.copied[0].split("\n")[0], "Removes a line.");
});

test("no use, a state this page does not know, or a shape that is none: exactly as today", async () => {
  const uses = [null, { state: "later", place: "~/x", why: "new words" }, { state: "constructor" }, "can", ["can"]];
  const t = await page({ findings: uses.map((u, i) => FINDING("f" + i, u)), changes: [] });
  for (let i = 0; i < uses.length; i++) {
    assert.deepStrictEqual(t.edit(i).children.map((n) => n.className), t.edit(0).children.map((n) => n.className), "row " + i);
    assert.deepStrictEqual(labels(t.edit(i)), ["Copy"]);
    assert.deepStrictEqual(answers(t, i), ["Used it", "Not useful", "Later"]);
    assert.strictEqual(byCls(t.row(i), "apprun-use-note").length, 0);
  }
});

test("a use on a finding with no words to show draws nothing and hides no answer", async () => {
  const t = await page({ findings: [FINDING("a", CAN(), { edit: undefined }), FINDING("b", USED(), { edit: undefined })] });
  assert.deepStrictEqual(labels(t.row(0)), ["Used it", "Not useful", "Later"]);
  assert.deepStrictEqual(labels(t.row(1)), ["Used it", "Not useful", "Later"]);
});

test("in every state the element right before the edit's button is the warning", async () => {
  const uses = [null, CAN(), USED(), { state: "changed" }, { state: "copy", why: "w" }];
  const t = await page({ findings: uses.map((u, i) => FINDING("f" + i, u)) });
  for (let i = 0; i < uses.length; i++) {
    const kids = t.edit(i).children;
    const at = kids.findIndex((n) => n.tag === "button");
    assert.ok(at > 0, "row " + i + " has a button");
    assert.match(kids[at - 1].className, /\bapprun-edit-warn\b/, "row " + i);
  }
});

test("every string of the server is text", async () => {
  const evil = "<img src=x onerror=alert(1)>";
  const t = await page({
    findings: [FINDING("a", { state: "can", place: evil + "p" }), FINDING("b", { state: "copy", why: evil + "w" })],
    changes: [CHANGE({ skill: evil + "s", can_undo: false, why: evil + "n" })],
  });
  assert.strictEqual(texts(t.edit(0), "apprun-use-note")[0], "Writes to " + evil + "p");
  assert.strictEqual(texts(t.edit(1), "apprun-use-note")[0], evil + "w");
  assert.deepStrictEqual(texts(t.changes()[0], "apprun-use-skill"), [evil + "s"]);
  assert.deepStrictEqual(texts(t.changes()[0], "apprun-use-why"), [evil + "n"]);
  assert.strictEqual(t.body.all((n) => n.tag === "img").length, 0);
});

// --- Use this and Undo ----------------------------------------------------------------------------------------------------------------------

test("Use this: one POST, Writing… and every button of the row off until the page was read again, then the keyboard is on Undo", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").focus();
  const use = btn(t.row(), "Use this");
  use.click();
  use.click();
  await tick();
  assert.deepStrictEqual(plain(t.box.posts), [[APP + "/runs/" + RUN + "/use", { finding_id: "a" }]]);
  assert.deepStrictEqual(buttons(t.row()).map((n) => [n.textContent, n.disabled]), [["Writing…", true], ["Not useful", true], ["Later", true]]);
  t.box.findings = [FINDING("a", USED(), { answer: { answer: "used", at: "2026-12-29T02:00:00Z" } })];
  t.box.changes = [CHANGE()];
  d.ok({ finding_id: "a", state: "used" });
  await tick();
  assert.deepStrictEqual(labels(t.row()), ["Undo"]);
  assert.strictEqual(btn(t.row(), "Undo").disabled, false);
  assert.strictEqual(t.focused(), btn(t.row(), "Undo"));
  assert.strictEqual(t.changes().length, 1, "Changed by you shows it at once");
  assert.ok(t.row().textContent.includes("Marked: Used it"));
  assert.deepStrictEqual(errs(t.row()), []);
});

test("Undo on the row: the change's id is sent, and the keyboard is on Use this", async () => {
  const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()] });
  const d = deferred();
  t.box.post = () => d.p;
  btn(t.row(), "Undo").focus();
  btn(t.row(), "Undo").click();
  await tick();
  assert.deepStrictEqual(plain(t.box.posts), [[APP + "/undo", { change_id: "c1" }]]);
  assert.strictEqual(btn(t.row(), "Writing…").disabled, true);
  t.box.findings = [FINDING("a", CAN(), { answer: { answer: "later", at: "2026-12-29T03:00:00Z" }, needs_you: false })];
  t.box.changes = [];
  d.ok({ finding_id: "a", state: "can" });
  await tick();
  assert.deepStrictEqual(labels(t.row()), ["Use this", "Not useful", "Later"]);
  assert.strictEqual(t.focused(), btn(t.row(), "Use this"));
  assert.strictEqual(t.changes().length, 0);
});

test("the keyboard is not taken from where the person went while it was writing", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").click();
  await tick();
  btn(t.body, "Read again").focus();
  t.box.findings = [FINDING("a", USED())];
  d.ok({ finding_id: "a", state: "used" });
  await tick();
  assert.strictEqual(t.focused().textContent, "Read again");
});

test("a refusal is said in the row, in the words for its code, and the button is back with the keyboard", async () => {
  const words = {
    changed: "The skill changed since this report.",
    twice: "This skill is in two places with the same text.",
    copy_only: "CuliBox does not write this file. Copy the words instead.",
    newer_change: "Undo the newer change of this skill first.",
    running: "This run is still going.",
    // The server says why nothing was changed: a full disk, no permission, the audit log.
    failed: "The words could not be used: server words",
    no_finding: "server words",
    constructor: "server words",
  };
  for (const [code, said] of Object.entries(words)) {
    const t = await page({ findings: [FINDING("a", CAN())], post: () => { throw refused(code, "server words", code === "failed" ? 500 : 409); } });
    btn(t.row(), "Use this").focus();
    btn(t.row(), "Use this").click();
    await tick();
    assert.deepStrictEqual(errs(t.row()), [said], code);
    const again = code === "changed" || code === "copy_only";
    assert.strictEqual(t.reads(), again ? 2 : 1, code + ": only a changed skill, or one that is not written, has the list read again");
    assert.strictEqual(t.focused(), btn(t.row(), "Use this"), code);
    assert.strictEqual(btn(t.row(), "Use this").disabled, false, code);
  }
});

test("an answer with no code is shown as the other rows show one", async () => {
  const t = await page({ findings: [FINDING("a", CAN())], post: () => { throw new TypeError("Failed to fetch"); } });
  btn(t.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["The words could not be used: Failed to fetch"]);
  const u = await page({ findings: [FINDING("a", USED())], post: () => { throw refused("", "boom", 500); } });
  btn(u.row(), "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(u.row()), ["The change could not be undone: boom"]);
});

test("after changed the row turns to Look again and the sentence is said once", async () => {
  const t = await page({ findings: [FINDING("a", CAN())] });
  t.box.post = () => {
    t.box.findings = [FINDING("a", { state: "changed", why: "The skill changed since this report." })];
    throw refused("changed");
  };
  btn(t.row(), "Use this").focus();
  btn(t.row(), "Use this").click();
  await tick();
  assert.ok(btn(t.row(), "Look again"));
  assert.strictEqual(t.focused(), btn(t.row(), "Look again"), "the pressed button is gone: the keyboard goes to the one in its place");
  assert.strictEqual(t.row().textContent.split("The skill changed since this report.").length - 1, 1);
});

test("written, but the page cannot be read again: the row says where it stands and that the read failed", async () => {
  const t = await page({ findings: [FINDING("a", CAN())], post: () => ({ finding_id: "a", state: "used" }) });
  t.box.get = (p) => { if (p.endsWith("/findings")) throw refused("", "down", 500); };
  t.box.changes = [CHANGE()];
  btn(t.row(), "Use this").click();
  await tick();
  assert.ok(!btn(t.row(), "Use this") && !btn(t.row(), "Writing…"), "it is in the skill: not offered again");
  assert.deepStrictEqual(errs(t.row()), ["The findings could not be read: down"]);
  assert.strictEqual(t.changes().length, 1, "Undo is still found below");
});

// heldFindings: from here on each findings read waits, holding what the server had when it was asked.
function heldFindings(t) {
  const held = [];
  t.box.get = (p) => {
    if (!p.endsWith("/findings")) return undefined;
    const d = deferred();
    const had = plain({ findings: t.box.findings });
    held.push({ answer: () => d.ok(had), fail: d.no });
    return d.p;
  };
  return held;
}
const marked = (t, i) => [texts(t.row(i), "apprun-finding-mark"), byCls(t.row(i), "chip-needs").length, labels(t.row(i))];
const IN_SKILL = [["Marked: Used it"], 0, ["Undo"]];

test("two presses on two rows: an older read that comes back last changes nothing, and both rows end with their mark", async () => {
  const t = await page({ findings: [FINDING("a", CAN()), FINDING("b", CAN())], post: (p, body) => ({ finding_id: body.finding_id, state: "used" }) });
  const held = heldFindings(t);
  t.box.findings = [DONE("a"), FINDING("b", CAN())];
  btn(t.row(0), "Use this").click();
  await tick();
  t.box.findings = [DONE("a"), DONE("b", "c2")];
  btn(t.row(1), "Use this").click();
  await tick();
  assert.strictEqual(held.length, 2);
  held[1].answer();
  await tick();
  held[0].answer();
  await tick();
  assert.deepStrictEqual(marked(t, 0), IN_SKILL);
  assert.deepStrictEqual(marked(t, 1), IN_SKILL);
});

test("an answer marked after a read failed is not put back by a read asked before it", async () => {
  const t = await page({ findings: [FINDING("a", USED()), FINDING("b", CAN())], changes: [CHANGE()] });
  t.box.post = (p, body) => (p.endsWith("/undo") ? { finding_id: "a", state: "can" } : { finding_id: body.finding_id, answer: body.answer });
  t.box.get = (p) => { if (p.endsWith("/findings")) throw refused("", "down", 500); };
  btn(t.row(0), "Undo").click();
  await tick();
  const held = heldFindings(t);
  t.box.findings = [FINDING("a", CAN(), { answer: { answer: "later", at: "2026-12-29T03:00:00Z" } }), DONE("b")];
  btn(t.row(1), "Use this").click();
  await tick();
  btn(t.row(0), "Not useful").click();
  await tick();
  held[0].answer();
  await tick();
  assert.deepStrictEqual(texts(t.row(0), "apprun-finding-mark"), ["Marked: Not useful"]);
});

// --- a write under way and the view it ends in ---------------------------------------------------------------------------------------------

const open = async (t, run) => { t.run("apprunOpen({ project: 'infra-prod', app: 'skill-review' }, '" + run + "')"); await tick(); };
const writingRow = (t) => buttons(t.row()).map((n) => [n.textContent, n.disabled]);
const WRITING = [["Writing…", true], ["Not useful", true], ["Later", true]];

test("Read again, or the page opened again, while it writes: still Writing…, one POST, and the end is drawn in that view", async () => {
  for (const again of [async (t) => { btn(t.body, "Read again").click(); await tick(); }, (t) => open(t, RUN)]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
    btn(t.row(), "Use this").click();
    await again(t);
    assert.deepStrictEqual(writingRow(t), WRITING);
    btn(t.row(), "Writing…").onclick(); // even a press that got through asks nothing
    await tick();
    assert.strictEqual(t.box.posts.length, 1);
    t.box.findings = [DONE("a")];
    t.box.changes = [CHANGE()];
    d.ok({ finding_id: "a", state: "used" });
    await tick();
    assert.deepStrictEqual(marked(t, 0), IN_SKILL);
    assert.strictEqual(t.changes().length, 1);
  }
});

test("the write ends before the new view's findings are back: the old button they bring is not left", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").click();
  const held = heldFindings(t);
  btn(t.body, "Read again").click();
  await tick();
  t.box.findings = [DONE("a")];
  t.box.changes = [CHANGE()];
  d.ok({ finding_id: "a", state: "used" });
  await tick();
  // Whatever is out is answered the newest first, so the read asked before the write comes back after any asked beside it.
  for (let i = held.length - 1; i >= 0; i = held.findLastIndex((h) => !h.done)) {
    held[i].done = true;
    held[i].answer();
    await tick();
  }
  assert.strictEqual(held.length, 2, "read once more");
  assert.deepStrictEqual(marked(t, 0), IN_SKILL);
});

test("refused after Read again: the new view says so and offers the button again", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").click();
  btn(t.body, "Read again").click();
  await tick();
  d.no(refused("failed", "the disk is full, so nothing was changed", 500));
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["The words could not be used: the disk is full, so nothing was changed"]);
  assert.strictEqual(btn(t.row(), "Use this").disabled, false);
});

test("the answer to a write is lost after Read again: the new view is read again and shows what the file holds", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").click();
  btn(t.body, "Read again").click();
  await tick();
  t.box.findings = [DONE("a")]; // the write landed
  d.no(new TypeError("Failed to fetch"));
  await tick();
  assert.deepStrictEqual(marked(t, 0), IN_SKILL);
  assert.deepStrictEqual(errs(t.row()), ["The words could not be used: Failed to fetch"]);
});

test("another run while it writes: its finding of the same id is not writing, and the end asks for nothing", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", CAN())], post: () => d.p });
  btn(t.row(), "Use this").click();
  await open(t, OTHER);
  assert.deepStrictEqual(labels(t.row()), ["Use this", "Not useful", "Later"]);
  assert.strictEqual(btn(t.row(), "Use this").disabled, false);
  const asked = t.box.gets.length;
  d.ok({ finding_id: "a", state: "used" });
  await tick();
  assert.strictEqual(t.box.gets.length, asked);
  // Back on the run of the write, which is over: nothing is left "Writing…".
  await open(t, RUN);
  assert.ok(btn(t.row(), "Use this"));
});

test("written, but the findings come back with an error or without the row: not offered again, as the POST answered", async () => {
  const replies = [
    [{ findings: [], error: "the report could not be read" }, ["The findings in this report could not be read."]],
    [{ findings: [] }, []],
  ];
  for (const [reply, said] of replies) {
    const t = await page({ findings: [FINDING("a", CAN())], post: () => ({ finding_id: "a", state: "used" }) });
    t.box.get = (p) => (p.endsWith("/findings") ? reply : undefined);
    t.box.changes = [CHANGE()];
    btn(t.row(), "Use this").click();
    await tick();
    assert.ok(!btn(t.row(), "Use this") && !btn(t.row(), "Writing…"), JSON.stringify(reply));
    assert.ok(t.row().textContent.includes("In the skill."));
    assert.deepStrictEqual(errs(t.row()), said);
  }
});

test("not_noted: the skill was changed but not noted: said so and the page read again, never that nothing was changed", async () => {
  const words = "The skill was changed, but CuliBox could not note it.";
  const lost = () => { throw refused("not_noted", "The file could not be written. Nothing was changed.", 500); };
  const t = await page({ findings: [FINDING("a", CAN())] });
  t.box.post = () => { t.box.findings = [FINDING("a", USED())]; t.box.changes = [CHANGE()]; lost(); };
  btn(t.row(), "Use this").focus();
  btn(t.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), [words]);
  assert.strictEqual(t.reads(), 2);
  assert.strictEqual(t.changes().length, 1);
  assert.strictEqual(t.focused(), btn(t.row(), "Undo"), "the pressed button is gone");
  assert.ok(!t.body.textContent.includes("Nothing was changed"));
  // The read after it fails: still the same words, and the button to press again is there.
  const u = await page({ findings: [FINDING("a", CAN())], post: lost });
  u.box.get = (p) => { if (p.endsWith("/findings")) throw refused("", "down", 500); };
  btn(u.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(errs(u.row()), [words]);
  assert.strictEqual(btn(u.row(), "Use this").disabled, false);
  // And an Undo from the list.
  const v = await page({ findings: [], changes: [CHANGE()], post: lost });
  btn(v.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(v.changes()[0]), [words]);
  assert.strictEqual(v.reads(), 2);
});

test("used, and the server says it cannot be undone now: why stands where Undo would, under the warning", async () => {
  const why = "<b>Undo the newer change of this skill first.</b>";
  const used = (over) => Object.assign(USED(), over);
  const t = await page({ findings: [FINDING("a", used({ can_undo: false, why })), FINDING("b", used({ can_undo: false })),
    FINDING("c", used({ can_undo: true, why: "not shown" })), FINDING("d", used({ can_undo: "no" }))] });
  assert.deepStrictEqual(fromWarn(t.edit(0)), [["p", "Removes a line."], ["p", why]]);
  assert.deepStrictEqual(labels(t.row(0)), []);
  assert.deepStrictEqual(fromWarn(t.edit(1)), [["p", "Removes a line."]]);
  assert.deepStrictEqual(labels(t.row(1)), []);
  for (const i of [2, 3]) assert.deepStrictEqual(fromWarn(t.edit(i)), [["p", "Removes a line."], ["button", "Undo"]], "row " + i);
});

test("a press that waits behind another stays Writing…: the page puts no time limit on a write", async () => {
  const held = [];
  const t = await page({ findings: [FINDING("a", CAN()), FINDING("b", USED())], post: () => { const d = deferred(); held.push(d); return d.p; } });
  btn(t.row(0), "Use this").click();
  btn(t.row(1), "Undo").click();
  await tick(40);
  assert.deepStrictEqual([0, 1].map((i) => buttons(t.row(i))[0].textContent), ["Writing…", "Writing…"]);
  assert.strictEqual(t.box.sent.length, 2);
  for (const opt of t.box.sent) assert.deepStrictEqual(Object.keys(opt).sort(), ["body", "credentials", "headers", "method"]);
});

test("copy_only on Use this: the row turns to Copy by itself, with the keyboard on it", async () => {
  const why = "CuliBox does not write a skill that runs a command while it loads.";
  const t = await page({ findings: [FINDING("a", CAN())] });
  t.box.post = () => { t.box.findings = [FINDING("a", { state: "copy", why })]; throw refused("copy_only", why, 422); };
  btn(t.row(), "Use this").focus();
  btn(t.row(), "Use this").click();
  await tick();
  assert.strictEqual(t.reads(), 2);
  assert.deepStrictEqual(labels(t.edit()), ["Copy"]);
  assert.deepStrictEqual(errs(t.row()), ["CuliBox does not write this file. Copy the words instead."]);
  assert.strictEqual(t.focused(), btn(t.row(), "Copy"));
});

test("copy_only on an Undo is said in the server's words, from the row and from the list: there is nothing to copy", async () => {
  const words = "CuliBox cannot write this skill now, so the change was not undone.";
  const post = () => { throw refused("copy_only", words, 422); };
  const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()], post });
  btn(t.row(), "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), [words]);
  const u = await page({ findings: [], changes: [CHANGE()], post });
  btn(u.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(u.changes()[0]), [words]);
});

test("changed on an Undo does not speak of a report", async () => {
  const post = () => { throw refused("changed", "The skill changed since, so the change was not undone."); };
  const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()], post });
  btn(t.row(), "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["The skill changed since."]);
  const u = await page({ findings: [], changes: [CHANGE()], post });
  btn(u.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(u.changes()[0]), ["The skill changed since."]);
  // A row that turns to Look again says it already, and the list's row whose why says it does not say it twice.
  const v = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()] });
  v.box.post = () => {
    v.box.findings = [FINDING("a", { state: "changed" })];
    v.box.changes = [CHANGE({ can_undo: false, why: "The skill changed since." })];
    post();
  };
  btn(v.row(), "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(v.row()), []);
  assert.strictEqual(v.row().textContent.split("The skill changed since").length - 1, 1);
  const w = await page({ findings: [], changes: [CHANGE()] });
  w.box.post = () => { w.box.changes = [CHANGE({ can_undo: false, why: "The skill changed since." })]; post(); };
  btn(w.changes()[0], "Undo").click();
  await tick();
  assert.strictEqual(w.changes()[0].textContent.split("The skill changed since").length - 1, 1);
});

// --- where a refusal stands -------------------------------------------------------------------------------------------------------------

const kids = (node) => node.children.map((n) => [n.tag, n.textContent]);

test("a refusal of Use this, Undo or Look again stands right under that button's lines, above the answers", async () => {
  const no = () => { throw refused("running"); };
  const said = ["p", "This run is still going."];
  const where = ["p", "Writes to ~/work/.claude/skills/release-notes"];
  const press = async (use, label, post) => {
    const t = await page({ findings: [FINDING("a", use)], post: post || no });
    btn(t.row(), label).click();
    await tick();
    assert.strictEqual(byCls(t.row(), "apprun-err").length, 1, label);
    assert.strictEqual(byCls(t.edit(), "apprun-err").length, 1, label + ": with the button, not under the answers");
    return { t, tail: fromWarn(t.edit()).slice(1) };
  };
  assert.deepStrictEqual((await press(CAN(), "Use this")).tail, [["button", "Use this"], where, said]);
  assert.deepStrictEqual((await press(USED(), "Undo")).tail, [["button", "Undo"], said]);
  // Look again is refused in the server's words: a run's code is not a file's.
  assert.deepStrictEqual((await press({ state: "changed" }, "Look again")).tail,
    [["button", "Look again"], ["p", "Starts one run."], ["p", "server words"]]);
  // A row that turned to Copy says it under Copy and why.
  const t = await page({ findings: [FINDING("a", CAN())] });
  t.box.post = () => { t.box.findings = [FINDING("a", { state: "copy", why: "why not" })]; throw refused("copy_only", "x", 422); };
  btn(t.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(fromWarn(t.edit()).slice(1),
    [["button", "Copy"], ["p", "why not"], ["p", "CuliBox does not write this file. Copy the words instead."]]);
});

test("the next press of the button takes its earlier refusal away", async () => {
  const t = await page({ findings: [FINDING("a", CAN())], post: () => { throw refused("running"); } });
  btn(t.row(), "Use this").click();
  await tick();
  assert.strictEqual(errs(t.row()).length, 1);
  t.box.post = () => deferred().p;
  btn(t.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), []);
});

test("another run whose detail is still being read when the refusal comes says it once its rows are there", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
  btn(t.row(), "Look again").click();
  await open(t, OTHER);
  const slow = deferred();
  let held = false;
  t.box.get = (p) => {
    if (p !== APP + "/runs/" + OTHER || held) return undefined;
    held = true;
    return slow.p;
  };
  btn(t.body, "Read again").click();
  await tick();
  d.no(refused("refused", "no runs left today"));
  await tick();
  const run = { id: OTHER, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" };
  slow.ok({ run, steps: [], map: [], has_report: false });
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["no runs left today"]);
});

test("the refusal of an answer button stays under the answers, and pressing an answer takes the other refusal away", async () => {
  const t = await page({ findings: [FINDING("a", CAN())], post: () => { throw refused("", "not saved", 409); } });
  btn(t.row(), "Later").click();
  await tick();
  assert.deepStrictEqual(kids(t.row()).slice(-1), [["p", "not saved"]]);
  assert.strictEqual(byCls(t.edit(), "apprun-err").length, 0);
  t.box.post = () => { throw refused("running"); };
  btn(t.row(), "Use this").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["This run is still going."], "the answer's old line is gone at the next press");
  t.box.post = () => ({ at: "2026-12-29T03:00:00Z" });
  btn(t.row(), "Later").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), []);
});

// --- Look again -------------------------------------------------------------------------------------------------------------------------

test("Look again starts exactly what Run now starts, once, and says that it did", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", { state: "changed" }), FINDING("b", { state: "changed" })], post: () => d.p });
  btn(t.row(0), "Look again").focus();
  btn(t.row(0), "Look again").click();
  await tick();
  const starting = buttons(t.body).filter((n) => n.textContent === "Starting…");
  assert.strictEqual(starting.length, 2, "one run for the page: both rows wait");
  for (const b of starting) assert.strictEqual(b.getAttribute("aria-disabled"), "true");
  assert.strictEqual(t.focused(), starting[0], "the keyboard stays");
  starting[1].click();
  starting[0].click();
  d.ok({ app: {} });
  await tick();
  assert.deepStrictEqual(plain(t.box.posts), [[APP + "/run", {}]]);
  const done = buttons(t.body).filter((n) => n.textContent === "Started");
  assert.strictEqual(done.length, 2);
  assert.strictEqual(done[0].getAttribute("aria-disabled"), "true");
  assert.strictEqual(t.focused(), done[0]);
  done[0].click();
  assert.strictEqual(t.box.posts.length, 1);
  // All runs reads the history anew: the run just started is in it.
  const lists = () => t.box.gets.filter((p) => p.includes("/runs?")).length;
  const before = lists();
  btn(t.body, "All runs").click();
  await tick();
  assert.strictEqual(lists(), before + 1);
});

test("Look again refused: the server's words in the row, and it can be pressed again", async () => {
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => { throw refused("refused", "no runs left today"); } });
  btn(t.row(), "Look again").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["no runs left today"]);
  assert.strictEqual(btn(t.row(), "Look again").getAttribute("aria-disabled"), null);
  // A run's code is not a file's: a 500 "failed" must not say that a file could not be written.
  t.box.post = () => { throw refused("failed", "the log has the reason", 500); };
  btn(t.row(), "Look again").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["The run could not be started: the log has the reason"]);
  assert.strictEqual(t.box.posts.length, 2);
});

test("All runs before Look again is answered: the history is read with the new run, not left blank", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
  let list = [{ id: RUN, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" }];
  t.box.get = (p) => (p.startsWith(APP + "/runs?") ? { runs: list } : undefined);
  btn(t.row(), "Look again").click();
  btn(t.body, "All runs").click();
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-run").length, 1);
  list = [Object.assign({}, list[0], { id: OTHER, state: "running", class: "" })].concat(list);
  d.ok({ app: {} });
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-run").length, 2);
});

test("a warning with the started run is shown in the row that was pressed, as the card shows it", async () => {
  const warning = "It runs, but that could not be recorded.";
  const t = await page({ findings: [FINDING("a", { state: "changed" }), FINDING("b", { state: "changed" })], post: () => ({ app: {}, warning }) });
  btn(t.row(1), "Look again").click();
  await tick();
  const warned = (i) => byCls(t.row(i), "apprun-warn").filter((n) => n.textContent === warning);
  assert.deepStrictEqual([warned(0).length, warned(1).length], [0, 1]);
  assert.strictEqual(warned(1)[0].getAttribute("role"), "alert");
});

test("Read again, or the page opened again, while Look again is asked: still Starting…, one run, and the end is drawn there", async () => {
  for (const again of [async (t) => { btn(t.body, "Read again").click(); await tick(); }, (t) => open(t, RUN)]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
    btn(t.row(), "Look again").click();
    await again(t);
    const starting = btn(t.row(), "Starting…");
    assert.strictEqual(starting.getAttribute("aria-disabled"), "true");
    starting.click();
    await tick();
    assert.strictEqual(t.box.posts.length, 1);
    d.ok({ app: {}, warning: "not recorded" });
    await tick();
    assert.strictEqual(btn(t.row(), "Started").getAttribute("aria-disabled"), "true");
    assert.ok(t.row().textContent.includes("not recorded"));
  }
});

test("Look again answered while the new view is still being read: it says Started once the view is there", async () => {
  for (const what of ["/runs/" + RUN, "/findings"]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
    btn(t.row(), "Look again").click();
    const slow = deferred();
    let had;
    t.box.get = (p) => {
      if (!p.endsWith(what) || had) return undefined;
      had = what === "/findings" ? { findings: plain(t.box.findings) }
        : { run: { id: RUN, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" }, steps: [], map: [], has_report: false };
      return slow.p;
    };
    btn(t.body, "Read again").click();
    await tick();
    d.ok({ app: {}, warning: "not recorded" });
    await tick();
    slow.ok(had);
    await tick();
    assert.ok(btn(t.row(), "Started"), what);
    assert.ok(t.row().textContent.includes("not recorded"), what);
    assert.strictEqual(t.box.posts.length, 1);
  }
});

test("Look again refused after Read again: the new view says so and offers it again", async () => {
  for (const slowFindings of [false, true]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
    btn(t.row(), "Look again").click();
    const held = slowFindings ? heldFindings(t) : [];
    btn(t.body, "Read again").click();
    await tick();
    d.no(refused("refused", "no runs left today"));
    await tick();
    for (const h of held) h.answer();
    await tick();
    assert.deepStrictEqual(errs(t.row()), ["no runs left today"], "slow " + slowFindings);
    assert.strictEqual(btn(t.row(), "Look again").getAttribute("aria-disabled"), null);
  }
});

test("a warning that arrives while the person is on All runs is shown there, until a run is opened", async () => {
  const warning = "It runs, but that could not be recorded.";
  const list = { runs: [{ id: RUN, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" }] };
  const shown = (t) => byCls(t.body, "apprun-warn").filter((n) => n.textContent === warning);
  // From the run's page, and from the page closed and opened again on its history.
  for (const leave of [async (t) => { btn(t.body, "All runs").click(); await tick(); }, (t) => open(t, "")]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
    t.box.get = (p) => (p.startsWith(APP + "/runs?") ? list : undefined);
    btn(t.row(), "Look again").click();
    await leave(t);
    assert.strictEqual(shown(t).length, 0);
    d.ok({ app: {}, warning });
    await tick();
    assert.strictEqual(shown(t).length, 1);
    assert.strictEqual(shown(t)[0].getAttribute("role"), "alert");
    assert.strictEqual(byCls(t.body, "apprun-run").length, 1);
    byCls(t.body, "apprun-run")[0].click();
    await tick();
    btn(t.body, "All runs").click();
    await tick();
    assert.strictEqual(shown(t).length, 0);
  }
});

test("a started run without a warning leaves the warning another run's answer left on All runs", async () => {
  const warning = "It runs, but that could not be recorded.";
  const held = [];
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => { const d = deferred(); held.push(d); return d.p; } });
  // The first answers on a run whose report offers no Look again: only All runs can say its warning.
  btn(t.row(), "Look again").click();
  t.box.findings = [FINDING("a", CAN())];
  await open(t, OTHER);
  held[0].ok({ app: {}, warning });
  await tick();
  // A press there finds the file changed: the row offers Look again, and it is not taken as already started.
  t.box.post = () => { t.box.findings = [FINDING("a", { state: "changed" })]; throw refused("changed"); };
  btn(t.row(), "Use this").click();
  await tick();
  t.box.post = () => { const d = deferred(); held.push(d); return d.p; };
  assert.strictEqual(btn(t.row(), "Look again").getAttribute("aria-disabled"), null);
  btn(t.row(), "Look again").click();
  btn(t.body, "All runs").click();
  await tick();
  held[1].ok({ app: {} });
  await tick();
  assert.strictEqual(byCls(t.body, "apprun-warn").filter((n) => n.textContent === warning).length, 1);
});

test("Look again refused while the same run's detail is still being read: the row says so once it is there", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
  btn(t.row(), "Look again").click();
  const slow = deferred();
  let held = false;
  t.box.get = (p) => {
    if (p !== APP + "/runs/" + RUN || held) return undefined;
    held = true;
    return slow.p;
  };
  btn(t.body, "Read again").click();
  await tick();
  d.no(refused("refused", "no runs left today"));
  await tick();
  const run = { id: RUN, trigger: "now", state: "succeeded", class: "ok", created: "2026-12-29T07:00:00+07:00" };
  slow.ok({ run, steps: [], map: [], has_report: false });
  await tick();
  assert.deepStrictEqual(errs(t.row()), ["no runs left today"]);
  assert.strictEqual(btn(t.row(), "Look again").getAttribute("aria-disabled"), null);
  // Said once: the next read does not bring it back.
  btn(t.body, "Read again").click();
  await tick();
  assert.deepStrictEqual(errs(t.row()), []);
});

test("a run starts for the app: another run's page does not offer Look again while one is starting", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", { state: "changed" })], post: () => d.p });
  btn(t.row(), "Look again").click();
  await open(t, OTHER);
  const starting = btn(t.row(), "Starting…");
  assert.ok(starting, labels(t.row()).join());
  starting.click();
  await tick();
  assert.strictEqual(t.box.posts.length, 1);
  d.ok({ app: {} });
  await tick();
  assert.strictEqual(btn(t.row(), "Started").getAttribute("aria-disabled"), "true");
});

test("another run's page says how the run ended: Started with its warning, in the row of the pressed finding or the first that offers it", async () => {
  const two = () => [FINDING("a", { state: "changed" }), FINDING("b", { state: "changed" })];
  // [what the other run holds, which of its rows says the warning]
  for (const [other, at] of [[two(), 1], [[FINDING("x", CAN()), FINDING("y", { state: "changed" })], 1]]) {
    const d = deferred();
    const t = await page({ findings: two(), post: () => d.p });
    btn(t.row(1), "Look again").click();
    t.box.findings = other;
    await open(t, OTHER);
    d.ok({ app: {}, warning: "not recorded" });
    await tick();
    assert.ok(btn(t.row(at), "Started"));
    assert.deepStrictEqual([0, 1].map((i) => t.row(i).textContent.includes("not recorded")), [at === 0, at === 1]);
    // Said in the row: not a second time on All runs.
    btn(t.body, "All runs").click();
    await tick();
    assert.ok(!t.body.textContent.includes("not recorded"));
  }
});

test("another run's page says the refusal in the row that showed Starting…, also when it is being read anew", async () => {
  const two = () => [FINDING("a", { state: "changed" }), FINDING("b", { state: "changed" })];
  for (const [other, at, anew] of [[two(), 1, false], [[FINDING("x", CAN()), FINDING("y", { state: "changed" })], 1, false], [two(), 1, true]]) {
    const d = deferred();
    const t = await page({ findings: two(), post: () => d.p });
    btn(t.row(1), "Look again").click();
    t.box.findings = other;
    await open(t, OTHER);
    assert.ok(btn(t.row(at), "Starting…"));
    const held = anew ? heldFindings(t) : [];
    if (anew) {
      btn(t.body, "Read again").click();
      await tick();
    }
    d.no(refused("refused", "no runs left today"));
    await tick();
    for (const h of held) h.answer();
    await tick();
    assert.deepStrictEqual([0, 1].map((i) => errs(t.row(i))), [0, 1].map((i) => (i === at ? ["no runs left today"] : [])), "anew " + anew);
    assert.strictEqual(btn(t.row(at), "Look again").getAttribute("aria-disabled"), null);
  }
});

// --- Changed by you -------------------------------------------------------------------------------------------------------------------------

test("Changed by you stands below the findings, a row for each change: the skill, the day, Undo or why not", async () => {
  const t = await page({ findings: [], changes: [CHANGE(), CHANGE({ id: "c2", finding_id: "z", skill: "deploy-notes", at: "2026-12-20T09:00:00+07:00", can_undo: false,
    why: "Undo the newer change of this skill first." })] });
  assert.deepStrictEqual(t.body.children.slice(-2).map((n) => byCls(n, "apprun-h2")[0].textContent), ["Findings", "Changed by you"]);
  const [one, two] = t.changes();
  assert.deepStrictEqual([texts(one, "apprun-use-skill"), texts(one, "apprun-use-day"), labels(one)], [["release-notes"], ["29 Dec"], ["Undo"]]);
  assert.deepStrictEqual([texts(two, "apprun-use-skill"), texts(two, "apprun-use-day"), labels(two)], [["deploy-notes"], ["20 Dec"], []]);
  assert.deepStrictEqual(texts(two, "apprun-use-why"), ["Undo the newer change of this skill first."]);
});

test("a change is named by its suggestion's title when this run's findings have it, as text", async () => {
  const title = "<img src=x onerror=1> Keep them short.";
  const t = await page({ findings: [FINDING("a", USED(), { title })],
    changes: [CHANGE(), CHANGE({ id: "c2", finding_id: "gone", can_undo: false, why: "Undo the newer change of this skill first." })] });
  assert.deepStrictEqual(texts(t.changes()[0], "apprun-use-title"), [title]);
  assert.deepStrictEqual(kids(t.changes()[0]),
    [["span", "release-notes"], ["span", "29 Dec"], ["span", title], ["button", "Undo"]], "read before the button");
  assert.strictEqual(byCls(t.changes()[1], "apprun-use-title").length, 0);
  assert.deepStrictEqual(kids(t.changes()[1]).map((k) => k[1]), ["release-notes", "29 Dec", "Undo the newer change of this skill first."]);
  const css = read("app.css");
  assert.match(css, /#app-runs-page \.apprun-use-title \{[^}]*flex: 1 1 100%;[^}]*overflow-wrap: anywhere;/);
});

test("Changed by you is not there when there is none, nor on a server without the route; a failed read says so", async () => {
  const none = await page({ findings: [FINDING("a", null)] });
  assert.ok(!none.body.textContent.includes("Changed by you"));
  assert.ok(none.box.gets.includes(APP + "/skill-changes"));
  const old = await page({ findings: [FINDING("a", null)], get: (p) => { if (p.endsWith("/skill-changes")) throw refused("", "not found", 404); } });
  assert.ok(!old.body.textContent.includes("Changed by you"));
  assert.deepStrictEqual(errs(old.body), []);
  const down = await page({ findings: [FINDING("a", null)], get: (p) => { if (p.endsWith("/skill-changes")) throw refused("", "down", 500); } });
  assert.deepStrictEqual(errs(down.body), ["The changes could not be read: down"]);
});

test("Undo in the list: Writing…, then the keyboard is on the finding's Use this, or else on the next Undo", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE(), CHANGE({ id: "c2", finding_id: "z", skill: "deploy-notes" })], post: () => d.p });
  btn(t.changes()[0], "Undo").focus();
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(plain(t.box.posts), [[APP + "/undo", { change_id: "c1" }]]);
  assert.strictEqual(btn(t.changes()[0], "Writing…").disabled, true);
  assert.strictEqual(btn(t.row(), "Writing…").disabled, true, "the same change on the row above waits too");
  t.box.findings = [FINDING("a", CAN())];
  t.box.changes = [CHANGE({ id: "c2", finding_id: "z", skill: "deploy-notes" })];
  d.ok({ finding_id: "a", state: "can" });
  await tick();
  assert.strictEqual(t.focused(), btn(t.row(), "Use this"));

  // A change whose suggestion is not in this report.
  t.box.post = () => { t.box.changes = [CHANGE({ id: "c3", finding_id: "y" })]; return { finding_id: "z", state: "can" }; };
  btn(t.changes()[0], "Undo").focus();
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.strictEqual(t.focused(), btn(t.changes()[0], "Undo"));

  // The last one: nothing left to undo, so the keyboard goes to Read again, not to the page.
  t.box.post = () => { t.box.changes = []; return { finding_id: "y", state: "can" }; };
  btn(t.changes()[0], "Undo").focus();
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.strictEqual(t.focused().textContent, "Read again");
});

test("a refused Undo in the list is said in its row; after changed the list is read again", async () => {
  const t = await page({ findings: [], changes: [CHANGE()], post: () => { throw refused("newer_change"); } });
  btn(t.changes()[0], "Undo").focus();
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(t.changes()[0]), ["Undo the newer change of this skill first."]);
  assert.strictEqual(t.reads(), 1);
  assert.strictEqual(t.focused(), btn(t.changes()[0], "Undo"));
  t.box.post = () => { t.box.changes = [CHANGE({ can_undo: false, why: "The skill changed since." })]; throw refused("changed"); };
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.strictEqual(t.reads(), 2);
  assert.deepStrictEqual(errs(t.changes()[0]), [], "the row's why already says it");
  assert.strictEqual(t.changes()[0].textContent.split("The skill changed since").length - 1, 1);
});

test("a refused Undo in the list keeps the keyboard at the list, where the reason is: not on a button far up the page", async () => {
  // The change stays listed without a button, and its finding turns to Look again: focusing that would scroll the reason away.
  for (const why of ["The skill changed since.", "Another reason."]) {
    const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()] });
    t.box.post = () => {
      t.box.findings = [FINDING("a", { state: "changed" })];
      t.box.changes = [CHANGE({ can_undo: false, why })];
      throw refused("changed");
    };
    btn(t.changes()[0], "Undo").focus();
    btn(t.changes()[0], "Undo").click();
    await tick();
    assert.ok(btn(t.row(), "Look again"));
    assert.ok(t.changes()[0].contains(t.focused()), why + ": " + t.focused().textContent);
    assert.strictEqual(t.focused().textContent, "The skill changed since.", why);
    assert.strictEqual(t.focused().getAttribute("tabindex"), "-1");
  }
});

test("Undo in the list, then the findings cannot be read: the line is shown where it is seen, though the change is gone", async () => {
  const gone = async (findings) => {
    const t = await page({ findings, changes: [CHANGE()] });
    t.box.post = () => { t.box.changes = []; return { finding_id: "a", state: "can" }; };
    t.box.get = (p) => { if (p.endsWith("/findings")) throw refused("", "down", 500); };
    btn(t.changes()[0], "Undo").click();
    await tick();
    assert.strictEqual(t.changes().length, 0);
    assert.deepStrictEqual(errs(t.body), ["The findings could not be read: down"]);
    return t;
  };
  // The finding is on the page: its row.
  const here = await gone([FINDING("a", USED())]);
  assert.deepStrictEqual(errs(here.row()), ["The findings could not be read: down"]);
  // It is not: under "Changed by you", which stands for the line alone.
  const away = await gone([]);
  assert.deepStrictEqual(errs(byCls(away.body, "apprun-use-changes")[0]), ["The findings could not be read: down"]);
});

test("a refusal whose change and finding are both gone is said under Changed by you, until the next press", async () => {
  const t = await page({ findings: [], changes: [CHANGE(), CHANGE({ id: "c2", finding_id: "z" })] });
  t.box.post = () => { t.box.changes = [CHANGE({ id: "c2", finding_id: "z" })]; throw refused("changed"); };
  btn(t.changes()[0], "Undo").focus();
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(byCls(t.body, "apprun-use-changes")[0]), ["The skill changed since."]);
  assert.strictEqual(t.focused().textContent, "The skill changed since.", "the keyboard stands on the line, at the list");
  t.box.post = () => ({ finding_id: "z", state: "can" });
  btn(t.changes()[0], "Undo").click();
  await tick();
  assert.deepStrictEqual(errs(t.body), []);
});

test("an Undo under way is Writing… on every run of the app, and its end reads the run on screen again", async () => {
  // From the list, or from the finding's row.
  for (const press of [(t) => btn(t.changes()[0], "Undo").click(), (t) => btn(t.row(), "Undo").click()]) {
    const d = deferred();
    const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()], post: () => d.p });
    press(t);
    t.box.findings = [FINDING("z", USED())]; // another run's report, with a row of the same change
    await open(t, OTHER);
    const undo = [btn(t.changes()[0], "Writing…"), btn(t.row(), "Writing…")];
    assert.deepStrictEqual(undo.map((b) => !!b && b.disabled), [true, true]);
    for (const b of undo) b.onclick();
    await tick();
    assert.strictEqual(t.box.posts.length, 1);
    t.box.findings = [FINDING("z", CAN())];
    t.box.changes = [];
    const reads = t.reads();
    d.ok({ finding_id: "a", state: "can" });
    await tick();
    assert.strictEqual(t.changes().length, 0);
    assert.strictEqual(t.reads(), reads + 1);
    assert.ok(btn(t.row(), "Use this"));
  }
});

test("an Undo refused while another run is on screen is said in the list's row", async () => {
  const d = deferred();
  const t = await page({ findings: [FINDING("a", USED())], changes: [CHANGE()], post: () => d.p });
  btn(t.row(), "Undo").click();
  t.box.findings = [];
  await open(t, OTHER);
  d.no(refused("newer_change"));
  await tick();
  assert.deepStrictEqual(errs(t.changes()[0]), ["Undo the newer change of this skill first."]);
  assert.strictEqual(btn(t.changes()[0], "Undo").disabled, false);
});

// --- a findings reply that is late -----------------------------------------------------------------------------------------------------------

test("a findings reply older than the newest one asked for is dropped, an answer or a failure", async () => {
  for (const late of [(h) => h.answer(), (h) => h.fail(refused("", "down", 500))]) {
    const t = await page({ findings: [FINDING("a", CAN())] });
    const held = heldFindings(t);
    btn(t.body, "Read again").click();
    await tick();
    t.box.findings = [DONE("a")];
    btn(t.body, "Read again").click();
    await tick();
    assert.strictEqual(held.length, 2);
    held[1].answer();
    await tick();
    late(held[0]);
    await tick();
    assert.deepStrictEqual(marked(t, 0), IN_SKILL);
    assert.deepStrictEqual(errs(t.body), []);
  }
});

// --- the file -------------------------------------------------------------------------------------------------------------------------------

test("on the phone the new buttons are at the tap height, and a long skill name wraps in the list", () => {
  const rule = (file, sel) => {
    const css = read(file).replace(/\/\*[\s\S]*?\*\//g, "");
    const m = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].find((r) => r[1].trim() === sel);
    assert.ok(m, file + ": " + sel);
    return m[2];
  };
  assert.match(rule("phone.css", "#app-runs-page .apprun-use-btn"), /min-height: var\(--tap\);/);
  assert.match(rule("app.css", "#app-runs-page .apprun-use-skill"), /overflow-wrap: anywhere;/);
  assert.match(rule("app.css", "#app-runs-page .apprun-use-change"), /flex-wrap: wrap;/);
});

test("apprunuse.js: every top-level name starts with apprunUse, no markup call, and index.html loads it", () => {
  const src = read("apprunuse.js");
  const names = [...src.matchAll(/^(?:async\s+)?(?:function|const|let|var|class)\s+([A-Za-z_$][\w$]*)/gm)].map((m) => m[1]);
  assert.ok(names.length > 3, "names found");
  assert.deepStrictEqual(names.filter((n) => !n.startsWith("apprunUse")), []);
  const code = src.replace(/^\s*\/\/.*$/gm, "");
  for (const bad of [/\.innerHTML\b/, /\.outerHTML\b/, /insertAdjacentHTML/, /DOMParser/, /document\.write/, /createContextualFragment/]) assert.doesNotMatch(code, bad);
  assert.ok(read("index.html").includes('<script src="/apprunuse.js"></script>'));
});
