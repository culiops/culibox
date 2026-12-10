"use strict";
// camehome.js: the profile page's "Came home" list as data (cameHomeModel), its drawing, which must put every
// repo-chosen string on the page as text and offer no merge, and the reload / poll / bring-home calls.
// No jsdom in this repo: a small fake DOM stands in.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const STATIC = path.join(__dirname, "..", "static");
const SRC = fs.readFileSync(path.join(STATIC, "camehome.js"), "utf8");
const C = require("../static/camehome.js");

const D = () => ({
  repo: "/r", base: "main",
  branches: [{ branch: "feat", ahead: 2, review: "git -C /r log -p main..box/feat", flagged: 1, record: "r1" }],
  on_base: [{ branch: "old", tip: "t1", how: "merged" }],
});

test("cameHomeModel: rows, flags and the head line that says what the list is and what to do", () => {
  const m = C.cameHomeModel(D());
  assert.strictEqual(m.title, "Came home");
  assert.strictEqual(m.note, "Work your boxes brought home that is not on main yet. Review a branch, then merge it in your repo or delete it.");
  assert.strictEqual(m.rows.length, 1);
  const r = m.rows[0];
  assert.deepStrictEqual([r.name, r.aheadText, r.flaggedText], ["box/feat", "2 commits not on main", "1 file flagged for your review"]);
  assert.deepStrictEqual([r.branch, r.ahead, r.review, r.flagged, r.record], ["feat", 2, "git -C /r log -p main..box/feat", 1, "r1"]);
  assert.strictEqual(m.empty, "");
  assert.deepStrictEqual([m.error, m.cut, m.returning, m.last, m.unchecked, m.tooLarge], ["", "", "", "", "", ""]);
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { base: "dev" })).note, "Work your boxes brought home that is not on dev yet. Review a branch, then merge it in your repo or delete it.");
  assert.ok(!("prune" in m) && !("merged" in m), "no prune command and no old merged list on the model");
});

const OB = (how, branch, more) => Object.assign({ branch, tip: "tip-" + branch, how }, more);

test("cameHomeModel: the merged line counts every merged entry, the button only the deletable ones, and the kept ones are named", () => {
  const d = { repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a"), OB("merged", "b"), OB("merged", "c", { checked_out: true }), OB("merged", "d", { flagged: 2 })] };
  const m = C.cameHomeModel(d).onBase.merged;
  assert.strictEqual(m.text, "4 box/* branches are merged into main.");
  assert.deepStrictEqual(m.deletable, [{ branch: "a", tip: "tip-a" }, { branch: "b", tip: "tip-b" }]);
  assert.strictEqual(m.count, 2);
  assert.strictEqual(m.kept, "1 is checked out and 1 has files flagged for review, so they are kept.");
  const one = C.cameHomeModel({ repo: "/r", base: "dev", branches: [], on_base: [OB("merged", "a")] }).onBase.merged;
  assert.deepStrictEqual([one.text, one.kept, one.count], ["1 box/* branch is merged into dev.", "", 1]);
  const co = C.cameHomeModel({ repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a"), OB("merged", "b", { checked_out: true })] }).onBase.merged;
  assert.strictEqual(co.kept, "1 is checked out, so it is kept.");
  const fl = C.cameHomeModel({ repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a", { flagged: 1 }), OB("merged", "b", { flagged: 3 }), OB("merged", "c", { checked_out: true, flagged: 1 }), OB("merged", "e", { checked_out: true })] }).onBase.merged;
  assert.strictEqual(fl.kept, "2 are checked out and 2 have files flagged for review, so they are kept.", "a branch that is both counts once, as checked out");
  assert.strictEqual(fl.count, 0);
  assert.deepStrictEqual(fl.deletable, []);
  assert.strictEqual(C.cameHomeModel(d).onBase.merged.cut, "");
  assert.strictEqual(C.cameHomeModel(Object.assign({}, d, { on_base_cut: true })).onBase.merged.cut, "Showing the first 500; the rest show after these are deleted.");
});

test("cameHomeModel: same-changes entries are one sentence, worded by whether a merged line comes first", () => {
  const same = (n) => Array.from({ length: n }, (_, i) => OB("same-changes", "s" + i));
  const tail = " the same changes on main under other commits. They stay: the box still has them and would bring them back.";
  const withMerged = (n) => C.cameHomeModel({ repo: "/r", base: "main", branches: [], on_base: [OB("merged", "m")].concat(same(n)) }).onBase;
  assert.strictEqual(withMerged(8).same, "8 more have" + tail);
  assert.strictEqual(withMerged(1).same, "1 more has" + tail);
  const only = (n) => C.cameHomeModel({ repo: "/r", base: "dev", branches: [], on_base: same(n) }).onBase;
  assert.strictEqual(only(8).same, "8 box/* branches have" + tail.replace("main", "dev"));
  assert.strictEqual(only(1).same, "1 box/* branch has" + tail.replace("main", "dev"));
  assert.strictEqual(only(2).merged, null);
  assert.strictEqual(C.cameHomeModel(D()).onBase.same, "");
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [], on_base: [] }).onBase;
  assert.deepStrictEqual(none, { merged: null, same: "" });
  assert.deepStrictEqual(C.cameHomeModel({ repo: "/r", base: "main", branches: [] }).onBase, { merged: null, same: "" }, "no on_base at all");
});

test("cameHomeModel: unchecked and too-large lines", () => {
  const m = (x) => C.cameHomeModel(Object.assign(D(), x));
  assert.strictEqual(m({ unchecked: 3 }).unchecked, "3 branches are still being checked against main; they are listed as waiting for now. Open the tab again in a moment.");
  assert.strictEqual(m({ unchecked: 1 }).unchecked, "1 branch is still being checked against main; it is listed as waiting for now. Open the tab again in a moment.");
  assert.strictEqual(m({ too_large: 1 }).tooLarge, "1 branch is too large to check against main; it is listed as waiting.");
  assert.strictEqual(m({ too_large: 2 }).tooLarge, "2 branches are too large to check against main; they are listed as waiting.");
  assert.deepStrictEqual([m({}).unchecked, m({}).tooLarge, m({ unchecked: 0, too_large: 0 }).unchecked], ["", "", ""]);
});

test("cameHomeModel: plurals, no flag text for 0 flagged, a base other than main", () => {
  const d = { repo: "/r", base: "dev", branches: [{ branch: "a", ahead: 1, review: "x", flagged: 0 }, { branch: "b", ahead: 3, review: "y", flagged: 2 }], on_base: [OB("merged", "p"), OB("merged", "q")] };
  const m = C.cameHomeModel(d);
  assert.deepStrictEqual(m.rows.map((r) => [r.aheadText, r.flaggedText]), [["1 commit not on dev", ""], ["3 commits not on dev", "2 files flagged for your review"]]);
  assert.strictEqual(m.onBase.merged.text, "2 box/* branches are merged into dev.");
});

test("cameHomeModel: null, empty, error, cut, returning and the last return that did not run", () => {
  assert.strictEqual(C.cameHomeModel(null), null);
  assert.strictEqual(C.cameHomeModel(undefined), null);
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [], on_base: [] });
  assert.strictEqual(none.empty, "Nothing waiting: no box/* branch has work that is not on main.");
  assert.strictEqual(none.onBase.merged, null);
  const err = C.cameHomeModel({ repo: "", base: "", branches: [], error: "no base branch" });
  assert.strictEqual(err.error, "no base branch");
  assert.strictEqual(err.empty, "", "an error is not 'nothing waiting'");
  assert.strictEqual(err.note, "");
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { cut: true })).cut, "Showing the first 50.");
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { returning: true })).returning, "Bringing work home…");
  const lastOf = (last) => C.cameHomeModel(Object.assign(D(), { last })).last;
  const HEAD = "Last Bring work home did not run: ";
  assert.strictEqual(lastOf({ at: "t", skipped: "in-use" }), HEAD + "a session was using the private copy. Try again when it stops.");
  assert.strictEqual(lastOf({ at: "t", skipped: "unavailable" }), HEAD + "the box layer was not available. Start Docker or the box VM, then try again.");
  assert.strictEqual(lastOf({ at: "t", skipped: "other-instance" }), HEAD + "another CuliBox is using this copy.");
  assert.strictEqual(lastOf({ at: "t", skipped: "no-base" }), HEAD + "the repo has no main or master branch.");
  assert.strictEqual(lastOf({ at: "t", skipped: "deferred" }), HEAD + "it ran out of time. Try again.");
  assert.strictEqual(lastOf({ at: "t", skipped: "new-word" }), HEAD + "new-word.", "an unknown word is shown as it is");
  assert.strictEqual(lastOf({ at: "t", skipped: "", error: "git failed" }), HEAD + "it failed: git failed.");
  assert.strictEqual(lastOf({ at: "t", skipped: "toString" }), HEAD + "toString.", "a word is never looked up on the prototype");
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { last: { at: "x" } })).last, "", "a last with no reason says nothing");
});

test("cameHomeModel: skipped refs say the list is not total, and the empty state does not claim nothing is waiting", () => {
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [], skipped: 2 });
  assert.strictEqual(none.skipped, "2 box/* branches with names CuliBox does not use are not listed.");
  assert.strictEqual(none.empty, "");
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { skipped: 1 })).skipped, "1 box/* branch with a name CuliBox does not use is not listed.");
  assert.strictEqual(C.cameHomeModel(D()).skipped, "");
});

test("cameHomeModel: an unusable row or on_base entry is left out", () => {
  const m = C.cameHomeModel({ repo: "/r", base: "main", branches: [{ branch: "" }, null, { branch: "ok", ahead: 1, review: "r" }], on_base: [null, { branch: "", how: "merged", tip: "t" }, { branch: "x", how: "merged" }, { branch: "y", how: "other", tip: "t" }, OB("merged", "good")] });
  assert.strictEqual(m.rows.length, 1);
  assert.deepStrictEqual(m.onBase.merged.deletable, [{ branch: "good", tip: "tip-good" }], "no tip, no delete");
  assert.strictEqual(m.onBase.merged.text, "2 box/* branches are merged into main.", "a merged entry without a tip is still merged, but cannot be deleted");
  assert.strictEqual(m.onBase.same, "");
});

// --- the drawing --------------------------------------------------------------------------------

class El {
  constructor(tag) { this.tag = tag; this.children = []; this.className = ""; this.attrs = {}; this._text = "";
    // dataset.hfPath = "v" is the attribute data-hf-path, as in a browser.
    this.dataset = new Proxy({}, { set: (t, k, v) => { t[k] = String(v); this.attrs["data-" + String(k).replace(/[A-Z]/g, (m) => "-" + m.toLowerCase())] = String(v); return true; } }); this.disabled = false; }
  set textContent(v) { this.children = []; this._text = String(v); }
  get textContent() { return this._text + this.children.map((c) => c.textContent).join(""); }
  set innerHTML(v) { throw new Error("innerHTML must not be used: " + v); }
  append(...k) { for (const c of k) { c.parent = this; this.children.push(c); } }
  replaceChildren(...k) { this.children = []; this.append(...k); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  walk(f) { f(this); for (const c of this.children) c.walk(f); }
  all(pred) { const out = []; this.walk((n) => { if (pred(n)) out.push(n); }); return out; }
}
const buttons = (root) => root.all((n) => n.tag === "button");

// load runs camehome.js as the browser does: plain script, globals for what the page provides.
function load(over) {
  const root = new El("div");
  const g = Object.assign({
    document: { createElement: (t) => new El(t), createTextNode: (t) => { const e = new El("#text"); e.textContent = t; return e; }, getElementById: (id) => root.all((n) => n.id === id)[0] || null },
    profiles: [{ name: "p", clone_of: "/r" }, { name: "q" }],
    Date, Promise, setTimeout, clearTimeout, toasts: [], copied: [], calls: [], opened: [], files: [], quiet: 0,
    showToast(m, o) { g.toasts.push([m, o && o.error ? "error" : ""]); },
    copyText(t, done) { g.copied.push(t); done(true); },
    openHandback(r) { g.opened.push(r); },
    openReviewFile(q) { g.files.push(q); },
    refreshProfilesQuiet() { g.quiet++; },
    withPending: (el, label, fn) => fn(),
  }, over);
  g.window = g;
  const ctx = vm.createContext(g);
  vm.runInContext(fs.readFileSync(path.join(STATIC, "workhome.js"), "utf8") + "\n" + fs.readFileSync(path.join(STATIC, "handbackmodel.js"), "utf8") + "\n" + fs.readFileSync(path.join(STATIC, "safetyhome.js"), "utf8") + "\n" + fs.readFileSync(path.join(STATIC, "invisiblechars.js"), "utf8") + "\n" + SRC + "\n;this.__c = { cameHomeHost, cameHomeReload, cameHomeBringHome, cameHomeOverride, cameHomeDelete, cameHomeState, cameHomeDraw, cameHomeModel, cameHomeCount };", ctx);
  return Object.assign(ctx.__c, { g, root });
}
const tick = () => new Promise((r) => setImmediate(r));
const defer = () => { let res, rej; const p = new Promise((a, b) => { res = a; rej = b; }); return { p, res, rej }; };
const cls = (root, c) => root.all((n) => n.className.split(/\s+/).includes(c));
const mount = (c, name) => { const h = c.cameHomeHost(name); c.root.append(h); return h; };

test("cameHomeHost: draws through textContent only, no merge control, and each copy button copies its exact command", async () => {
  const evil = "<img src=x onerror=alert(1)>";
  const d = D();
  d.branches.push({ branch: evil, ahead: 1, review: "git -C '/r' log -p main..'box/" + evil + "'", record: "" });
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const all = host.all(() => true);
  assert.ok(all.every((n) => n.tag !== "img" && n.tag !== "script"), "no element was made from a branch name");
  assert.ok(host.textContent.includes("box/" + evil), "the name is on the page as characters");
  const labels = buttons(host).map((b) => b.textContent);
  assert.deepStrictEqual(labels, ["Review changes", "Review flags", "Copy review command", "Review changes", "Copy review command", "Delete 1…"]);
  assert.ok(!labels.some((l) => /merge|prune/i.test(l)), "no merge control and no prune command");
  assert.ok(!all.some((n) => n.tag === "a"), "no link out");
  buttons(host)[2].onclick();
  buttons(host)[4].onclick();
  assert.deepStrictEqual(c.g.copied, [d.branches[0].review, d.branches[1].review]);
  assert.deepStrictEqual(c.g.toasts, [["Command copied", ""], ["Command copied", ""]]);
  buttons(host)[1].onclick();
  assert.deepStrictEqual(c.g.opened, ["r1"], "Review flags opens the hand-back record");
  assert.ok(!host.textContent.includes("git refuses any branch"), "the prune hint is gone");
});

test("every waiting row has Review changes first, then the ghost Copy review command; it opens the panel at that branch (#426)", async () => {
  const d = D();
  d.branches.push({ branch: "plain", ahead: 1, review: "git -C /r log -p main..box/plain", record: "" });
  d.branches.push({ branch: "norev", ahead: 1, review: "", record: "" });
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const rows = cls(host, "pfv-came-row");
  assert.strictEqual(rows.length, 3);
  for (const row of rows) {
    const b = buttons(row);
    assert.strictEqual(b[0].textContent, "Review changes", "first on the row");
    assert.ok(/\bbtn\b/.test(b[0].className) && !/ghost/.test(b[0].className), "the row's main control");
    assert.strictEqual(b.filter((x) => x.textContent === "Review changes").length, 1, "once");
  }
  assert.strictEqual(buttons(rows[1]).map((x) => x.textContent).join("|"), "Review changes|Copy review command");
  assert.ok(/\bbtn-ghost\b/.test(buttons(rows[1])[1].className), "the copy command is the second choice, ghost");
  assert.deepStrictEqual(buttons(rows[2]).map((x) => x.textContent), ["Review changes"], "no command, no copy button, still a review");
  assert.strictEqual(buttons(rows[1])[0].attrs["aria-label"], "Review the changes of box/plain");
  buttons(rows[1])[0].onclick();
  buttons(rows[0])[0].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened)), [{ profile: "p", branch: "plain", of: "/r" }, { profile: "p", branch: "feat", of: "/r" }], "the panel at the branch, also for a row with a record");
});

test("a row with a hand-back record keeps one flag button, named for what it opens, apart from Review changes", async () => {
  const c = load({ api: async () => D() });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const row = cls(host, "pfv-came-row")[0];
  const names = buttons(row).map((b) => b.textContent);
  assert.deepStrictEqual(names, ["Review changes", "Review flags", "Copy review command"]);
  assert.strictEqual(buttons(row)[1].attrs["aria-label"], "Review the flagged files of box/feat");
  buttons(row)[0].onclick();
  buttons(row)[1].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened)), [{ profile: "p", branch: "feat", of: "/r" }, "r1"], "different panels: the branch's changes, and the record's flags with Mark reviewed");
});

test("the merged line, its kept sentence and the same-changes line are drawn, with a button only for deletable branches", async () => {
  const d = { repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a"), OB("merged", "b", { checked_out: true }), OB("same-changes", "s"), OB("same-changes", "t")], on_base_cut: true, unchecked: 2, too_large: 1 };
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const merged = cls(host, "pfv-came-merged");
  assert.strictEqual(merged.length, 1);
  assert.strictEqual(cls(merged[0], "pfv-came-line")[0].textContent, "2 box/* branches are merged into main.");
  assert.deepStrictEqual(cls(merged[0], "pfv-came-hint").map((n) => n.textContent), ["1 is checked out, so it is kept.", "Showing the first 500; the rest show after these are deleted."]);
  assert.deepStrictEqual(buttons(host).map((b) => b.textContent), ["Delete 1…"]);
  assert.strictEqual(buttons(host)[0].className, "btn btn-ghost btn-sm");
  assert.deepStrictEqual(cls(host, "pfv-came-same").map((n) => n.textContent), ["2 more have the same changes on main under other commits. They stay: the box still has them and would bring them back."]);
  assert.deepStrictEqual(cls(host, "pfv-came-status").map((n) => n.textContent), [
    "2 branches are still being checked against main; they are listed as waiting for now. Open the tab again in a moment.",
    "1 branch is too large to check against main; it is listed as waiting."]);
});

test("same-changes only: a line, no merged line and no button", async () => {
  const c = load({ api: async () => ({ repo: "/r", base: "main", branches: [], on_base: [OB("same-changes", "s")] }) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.strictEqual(cls(host, "pfv-came-merged").length, 0);
  assert.strictEqual(buttons(host).length, 0);
  assert.strictEqual(cls(host, "pfv-came-same")[0].textContent, "1 box/* branch has the same changes on main under other commits. They stay: the box still has them and would bring them back.");
  assert.strictEqual(cls(host, "pfv-came-msg").length, 1, "and the page still says nothing is waiting");
});

test("merged entries that are all kept: the line and the reason, no button", async () => {
  const c = load({ api: async () => ({ repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a", { checked_out: true })] }) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.strictEqual(buttons(host).length, 0);
  assert.strictEqual(cls(host, "pfv-came-line").map((n) => n.textContent).join("|"), "1 box/* branch is merged into main.");
  assert.strictEqual(cls(host, "pfv-came-hint")[0].textContent, "1 is checked out, so it is kept.");
});

// --- Delete -------------------------------------------------------------------------------------

const DEL = () => ({ repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a"), OB("merged", "b"), OB("merged", "c", { flagged: 1 })] });
// loadDel: a page whose GET answers DEL(); a POST is captured and answered by `post`.
function loadDel(post, confirm) {
  const posts = [], asked = [];
  const c = load({
    api: async (u, o) => { if (o && o.method === "POST") { posts.push([u, JSON.parse(o.body)]); return post(); } return DEL(); },
    askConfirm: async (o) => { asked.push(o); return confirm === undefined ? true : confirm; },
  });
  c.posts = posts; c.asked = asked;
  return c;
}

test("Delete asks once, naming how many and the repo, and POSTs names and tips", async () => {
  const c = loadDel(() => ({ deleted: ["a", "b"], kept: [] }));
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const btn = buttons(host)[0];
  assert.strictEqual(btn.textContent, "Delete 2…");
  await btn.onclick();
  assert.strictEqual(c.asked.length, 1);
  const q = c.asked[0];
  assert.strictEqual(q.title, "Delete 2 box/* branches?");
  assert.strictEqual(q.body, "They are merged into main, so no work is lost. CuliBox deletes them from /r and records each branch's last commit in its audit log.");
  assert.strictEqual(q.confirmLabel, "Delete");
  assert.strictEqual(q.danger, true);
  assert.deepStrictEqual(c.posts, [["/api/profiles/p/delete-branches", { branches: [{ branch: "a", tip: "tip-a" }, { branch: "b", tip: "tip-b" }] }]]);
  assert.deepStrictEqual(c.g.toasts, [["Deleted 2 box/* branches", ""]]);
});

test("Delete with one branch says branch, not branches", async () => {
  const c = load({ api: async (u, o) => (o ? { deleted: ["a"], kept: [] } : { repo: "/r", base: "main", branches: [], on_base: [OB("merged", "a")] }), askConfirm: async (o) => { c.q = o; return true; } });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  await buttons(host)[0].onclick();
  assert.strictEqual(c.q.title, "Delete 1 box/* branch?");
  assert.deepStrictEqual(c.g.toasts, [["Deleted 1 box/* branch", ""]]);
});

test("a cancelled confirm posts nothing and does not reload", async () => {
  const c = loadDel(() => ({ deleted: [], kept: [] }), false);
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  let gets = 0;
  const api = c.g.api;
  c.g.api = async (u, o) => { gets++; return api(u, o); };
  await buttons(host)[0].onclick();
  assert.strictEqual(c.asked.length, 1);
  assert.deepStrictEqual(c.posts, []);
  assert.strictEqual(gets, 0);
  assert.deepStrictEqual(c.g.toasts, []);
});

test("kept branches are named in the toast, and the list reloads after the answer", async () => {
  const c = loadDel(() => ({ deleted: ["a"], kept: [{ branch: "b", why: "moved" }, { branch: "x", why: "is checked out" }] }));
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  let gets = 0;
  const api = c.g.api;
  c.g.api = async (u, o) => { if (!o) gets++; return api(u, o); };
  await buttons(host)[0].onclick();
  assert.deepStrictEqual(c.g.toasts, [["Deleted 1 box/* branch \u00b7 2 kept: box/b moved, box/x is checked out", ""]]);
  assert.strictEqual(gets, 1, "reloaded once");
});

test("a refusal is an error toast and the list reloads", async () => {
  const c = loadDel(() => { throw Object.assign(new Error("the branches changed while deleting; nothing was deleted"), { status: 409 }); });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  let gets = 0;
  const api = c.g.api;
  c.g.api = async (u, o) => { if (!o) gets++; return api(u, o); };
  await buttons(host)[0].onclick();
  assert.deepStrictEqual(c.g.toasts, [["Delete failed: the branches changed while deleting; nothing was deleted", "error"]]);
  assert.strictEqual(gets, 1);
  const c2 = loadDel(() => { throw new Error(""); });
  await c2.cameHomeReload("p");
  await buttons(mount(c2, "p"))[0].onclick();
  assert.deepStrictEqual(c2.g.toasts, [["Delete failed: unknown error", "error"]]);
});

test("Delete runs inside withPending, so a second click while it runs is not possible", async () => {
  const c = loadDel(() => ({ deleted: ["a", "b"], kept: [] }));
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const labels = [];
  c.g.withPending = (el, label, fn) => { labels.push(label); return fn(); };
  await buttons(host)[0].onclick();
  assert.deepStrictEqual(labels, ["Deleting…"]);
});

test("a copy that fails says what to do, as an error", async () => {
  const c = load({ api: async () => D(), copyText(t, done) { done(false); } });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  buttons(host).find((b) => b.textContent === "Copy review command").onclick();
  assert.deepStrictEqual(c.g.toasts, [["Could not copy. Select the command and copy it.", "error"]]);
});

test("the section says when the list is cut, when a return runs, and why the last one did not", async () => {
  const c = load({ api: async () => Object.assign(D(), { cut: true, skipped: 1, returning: true, last: { at: "t", skipped: "deferred" } }), setTimeout: () => 0 });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(cls(host, "pfv-came-status").map((n) => n.textContent), ["Showing the first 50.", "1 box/* branch with a name CuliBox does not use is not listed.", "Bringing work home…", "Last Bring work home did not run: it ran out of time. Try again."]);
});

test("a repo with nothing waiting says so, and an error is shown as the server worded it", async () => {
  const c = load({ api: async () => ({ repo: "/r", base: "main", branches: [], on_base: [] }) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(cls(host, "pfv-came-msg").map((n) => n.textContent), ["Nothing waiting: no box/* branch has work that is not on main."]);
  const e = load({ api: async () => ({ repo: "", base: "", branches: [], error: "<b>no base</b>" }) });
  const eh = mount(e, "p");
  await e.cameHomeReload("p");
  assert.deepStrictEqual(cls(eh, "pfv-came-err").map((n) => n.textContent), ["<b>no base</b>"]);
  assert.ok(!eh.all((n) => n.tag === "b").length);
});

// --- the guard's list on a row (#405) ------------------------------------------------------------

const HFB = (host_files, more) => Object.assign({ branch: "feat", ahead: 2, review: "git -C /r log -p main..box/feat", flagged: 0, record: "", host_files }, more);
const dHF = (b) => ({ repo: "/r", base: "main", branches: Array.isArray(b) ? b : [b], on_base: [] });

test("cameHomeModel: host files become a line with the count; none and no error is no line", () => {
  const rows = (b) => C.cameHomeModel(dHF(b)).rows[0];
  const some = rows(HFB({ rows: [{ path: "CLAUDE.md", kind: "agent" }, { path: ".mcp.json", kind: "mcp" }, { path: ".envrc", kind: "env" }], count: 5 }));
  assert.deepStrictEqual(some.host, { text: "Runs on the host by itself: 5", error: "" }, "the words are the shared ones; the paths live in the panel");
  assert.strictEqual(rows(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 })).host.text, "Runs on the host by itself: 1");
  for (const hf of [{ rows: [], count: 0 }, undefined, null, "x", {}]) assert.strictEqual(rows(HFB(hf)).host, null, JSON.stringify(hf));
  const err = rows(HFB({ rows: [], count: 0, error: "did not finish in time; open the page again" }));
  assert.deepStrictEqual(err.host, { text: "", error: "did not finish in time; open the page again" });
  const bad = rows(HFB({ rows: [{ path: "" }, null, { kind: "x" }, { path: "ok", kind: "x" }], count: 1 }));
  assert.strictEqual(bad.host.text, "Runs on the host by itself: 1");
});

test("the row's host line is one link 'Runs on the host by itself: N' that opens the panel at that branch (#424)", async () => {
  const evil = "--output=x\n<img src=x onerror=alert(1)>";
  const d = dHF([
    HFB({ rows: [{ path: evil, kind: "agent" }, { path: "CLAUDE.md", kind: "agent" }], count: 2 }),
    HFB({ rows: [], count: 0 }, { branch: "quiet" }),
    HFB({ rows: [], count: 0, error: "could not list: git failed" }, { branch: "broken" }),
    HFB({ rows: [{ path: "x", kind: "env" }], count: 1 }, { branch: "flagged", flagged: 1, record: "rec9" }),
  ]);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const lines = cls(host, "pfv-came-host");
  assert.strictEqual(lines.length, 3, "none for the branch with nothing and no error");
  const links = cls(lines[0], "safety-home");
  assert.strictEqual(links.length, 1);
  assert.strictEqual(links[0].tag, "button");
  assert.strictEqual(links[0].textContent, "Runs on the host by itself: 2", "the one source's words");
  assert.ok(/\bbtn-ghost\b/.test(links[0].className) && /\bbtn-sm\b/.test(links[0].className), "kit classes");
  assert.strictEqual(cls(lines[0], "pfv-came-hf").length, 0, "no path buttons: the panel lists the files");
  assert.deepStrictEqual(buttons(lines[0]).map((b) => b.textContent), ["Runs on the host by itself: 2"], "no separate Review on the line");
  assert.ok(!lines[0].textContent.includes("onerror"), "the paths are not on the row");
  links[0].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened)), [{ profile: "p", branch: "feat", of: "/r" }], "the hostrun state, no record needed");
  assert.strictEqual(cls(lines[1], "pfv-came-host-err")[0].textContent, "could not list: git failed");
  assert.strictEqual(cls(lines[1], "safety-home").length, 0, "an error is a sentence, not a link");
  assert.ok(!/Runs on the host by itself: 0/.test(host.textContent));
  // a branch that has a hand-back record: its flag Review is the row's own; the host line is the same one link
  const rows = cls(host, "pfv-came-row");
  const flagReview = buttons(rows[3]).filter((b) => b.textContent === "Review flags");
  assert.strictEqual(flagReview.length, 1, "the row's flag Review stays, once");
  flagReview[0].onclick();
  assert.strictEqual(c.g.opened[1], "rec9");
  cls(lines[2], "safety-home")[0].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened[2])), { profile: "p", branch: "flagged", of: "/r" });
});

test("a hostile branch name is text on the row and data in the opener's selection", async () => {
  const evil = '<img src=x onerror=1>"x';
  const c = load({ api: async () => dHF(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 }, { branch: evil })) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const link = cls(host, "safety-home")[0];
  assert.strictEqual(link.textContent, "Runs on the host by itself: 1");
  link.onclick();
  assert.strictEqual(c.g.opened[0].branch, evil);
});

test("a row with host files keeps its other buttons; the text never says safe or clean", async () => {
  const c = load({ api: async () => dHF(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 })) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(buttons(host).map((b) => b.textContent), ["Review changes", "Copy review command", "Runs on the host by itself: 1"]);
  assert.doesNotMatch(host.textContent, /\b(clean|safe|no threats)\b/i);
});

// --- reload, poll, bring home -------------------------------------------------------------------

test("a profile that is not a private copy makes no request and draws nothing", async () => {
  const c = load({ api: async () => { throw new Error("no request expected"); } });
  const host = mount(c, "q");
  await c.cameHomeReload("q");
  assert.strictEqual(host.children.length, 0);
  assert.strictEqual(mount(load({ profiles: [], api() { throw new Error("no request"); } }), "p").children.length, 0);
});

test("a 409 removes the section, and any other failure keeps what was shown", async () => {
  let fail = null;
  const c = load({ api: async () => { if (fail) throw fail; return D(); } });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.ok(host.children.length === 1);
  fail = Object.assign(new Error("boom"), { status: 500 });
  await c.cameHomeReload("p");
  assert.ok(host.children.length === 1, "kept");
  assert.deepStrictEqual(c.g.toasts, [], "a failed list says nothing");
  fail = Object.assign(new Error("not a copy"), { status: 409 });
  await c.cameHomeReload("p");
  assert.strictEqual(host.children.length, 0, "no section");
});

test("an older reply landing after a newer one does not win", async () => {
  const a = defer(), b = defer();
  const replies = { a, b };
  const c = load({ api: (url) => replies[url.includes("/p/") ? "a" : "b"].p, profiles: [{ name: "p", clone_of: "/r" }, { name: "p2", clone_of: "/r" }] });
  const pa = c.cameHomeReload("p"), pb = c.cameHomeReload("p2");
  b.res(Object.assign(D(), { repo: "/second" }));
  await pb;
  a.res(Object.assign(D(), { repo: "/first" }));
  await pa;
  assert.strictEqual(c.cameHomeState.name, "p2");
  assert.strictEqual(c.cameHomeState.data.repo, "/second");
});

test("while a return runs it reloads every 3 s, and when it ends it refreshes the profile list", async () => {
  const timers = [];
  let returning = true;
  const c = load({ api: async () => Object.assign(D(), { returning }), setTimeout: (fn, ms) => { timers.push([fn, ms]); return timers.length; }, clearTimeout() {} });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(timers.map((t) => t[1]), [3000]);
  assert.strictEqual(c.g.quiet, 0);
  timers.shift()[0]();
  await tick();
  assert.deepStrictEqual(timers.map((t) => t[1]), [3000], "still returning: asks again");
  returning = false;
  timers.shift()[0]();
  await tick();
  assert.strictEqual(timers.length, 0, "stopped");
  assert.strictEqual(c.g.quiet, 1, "the profile list is refreshed once");
  assert.strictEqual(cls(host, "pfv-came-status").length, 0);
});

test("the poll stops after 5 minutes", async () => {
  const timers = [];
  let now = 1_000_000;
  const RealDate = Date;
  const FakeDate = Object.assign(function () { return new RealDate(now); }, { now: () => now });
  const c = load({ Date: FakeDate, api: async () => Object.assign(D(), { returning: true }), setTimeout: (fn, ms) => { timers.push([fn, ms]); return 1; }, clearTimeout() {} });
  mount(c, "p");
  await c.cameHomeReload("p");
  now += 4 * 60 * 1000;
  timers.shift()[0]();
  await tick();
  assert.strictEqual(timers.length, 1, "4 minutes in: still asking");
  now += 61 * 1000;
  timers.shift()[0]();
  await tick();
  assert.strictEqual(timers.length, 0, "past 5 minutes: it gave up");
});

test("the poll does not ask for a page that is gone", async () => {
  const timers = [];
  let asked = 0;
  const c = load({ api: async () => { asked++; return Object.assign(D(), { returning: true }); }, setTimeout: (fn) => { timers.push(fn); return 1; }, clearTimeout() {} });
  mount(c, "p");
  await c.cameHomeReload("p");
  c.root.children = [];
  timers.shift()();
  await tick();
  assert.strictEqual(asked, 1);
});

test("cameHomeBringHome: POST, a toast, then the list again; a refusal is an error toast", async () => {
  const calls = [];
  const c = load({ api: async (u, o) => { calls.push([o && o.method || "GET", u]); return o ? { started: true } : D(); } });
  mount(c, "p");
  const btn = new El("button");
  let pending = "";
  c.g.withPending = (el, label, fn) => { pending = label; assert.strictEqual(el, btn); return fn(); };
  await c.cameHomeBringHome("p", btn);
  assert.strictEqual(pending, "Starting…");
  assert.deepStrictEqual(calls, [["POST", "/api/profiles/p/bring-home"], ["GET", "/api/profiles/p/branches"]]);
  assert.deepStrictEqual(c.g.toasts, [["Bringing work home…", ""]]);
  assert.strictEqual(c.g.quiet, 1, "a return that was already over refreshes the profile list");

  const c2 = load({ api: async (u, o) => { if (o) throw new Error("already bringing this profile's work home"); return D(); } });
  await c2.cameHomeBringHome("p", null);
  assert.deepStrictEqual(c2.g.toasts, [["Bring work home failed: already bringing this profile's work home", "error"]]);
});

test("cameHomeBringHome with an override posts that one branch and word as JSON; a plain call still sends no body (#426)", async () => {
  const calls = [];
  const c = load({ api: async (u, o) => { calls.push([o && o.method || "GET", u, o && o.body, o && o.headers && JSON.stringify(o.headers)]); return o ? { started: true } : D(); } });
  mount(c, "p");
  await c.cameHomeBringHome("p", null, { branch: "<i>x", override: "old-history" });
  assert.deepStrictEqual(calls[0], ["POST", "/api/profiles/p/bring-home", JSON.stringify({ branch: "<i>x", override: "old-history" }), '{"Content-Type":"application/json"}']);
  assert.deepStrictEqual(c.g.toasts, [["Bringing work home\u2026", ""]]);
  calls.length = 0;
  await c.cameHomeBringHome("p", null);
  assert.deepStrictEqual(calls[0], ["POST", "/api/profiles/p/bring-home", undefined, undefined]);
});

test("cameHomeBringHome: a stale 409 toasts that the list changed, reads the profile and the list again, and is not a failure (#426)", async () => {
  const calls = [];
  const c = load({ api: async (u, o) => { calls.push([o && o.method || "GET", u]); if (o) throw Object.assign(new Error("box/b is no longer not-ff"), { status: 409, code: "stale" }); return D(); } });
  mount(c, "p");
  await c.cameHomeBringHome("p", null, { branch: "b", override: "overwrite" });
  assert.deepStrictEqual(c.g.toasts, [["The list changed; it is up to date now.", ""]]);
  assert.strictEqual(c.g.quiet, 1, "the profile list is read again");
  assert.deepStrictEqual(calls, [["POST", "/api/profiles/p/bring-home"], ["GET", "/api/profiles/p/branches"]]);
  // Another 409 (not stale) is an error toast and reads nothing.
  const c2 = load({ api: async (u, o) => { if (o) throw Object.assign(new Error("already bringing this profile's work home"), { status: 409, code: "busy" }); return D(); } });
  await c2.cameHomeBringHome("p", null, { branch: "b", override: "overwrite" });
  assert.deepStrictEqual(c2.g.toasts, [["Bring work home failed: already bringing this profile's work home", "error"]]);
  assert.strictEqual(c2.g.quiet, 0);
});

test("cameHomeOverride: one confirm; only OK posts; a row with no override asks nothing (#426)", async () => {
  const asked = [], posts = [];
  const mk = (answer) => load({ askChoice: async (o) => { asked.push(o); return answer; }, api: async (u, o) => { if (o) { posts.push(JSON.parse(o.body)); return { started: true }; } return D(); } });
  let c = mk("cancel");
  mount(c, "p");
  await c.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, null);
  assert.strictEqual(asked.length, 1);
  assert.deepStrictEqual([asked[0].title, asked[0].danger, asked[0].focusCancel], ["Overwrite box/feat?", true, true]);
  assert.deepStrictEqual(posts, []);
  c = mk("confirm");
  mount(c, "p");
  await c.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, null);
  await c.cameHomeOverride("p", { branch: "r", reason: "refused", overridable: true, detail: "d" }, null);
  assert.deepStrictEqual(posts, [{ branch: "feat", override: "overwrite" }, { branch: "r", override: "old-history" }]);
  asked.length = 0; posts.length = 0;
  await c.cameHomeOverride("p", { branch: "q", reason: "refused" }, null);
  await c.cameHomeOverride("p", { branch: "o", reason: "off" }, null);
  assert.deepStrictEqual([asked.length, posts.length], [0, 0]);
});

test("cameHomeOverride: the row's button is off while its confirm is open and back after Cancel; a second press meanwhile asks nothing (#426)", async () => {
  let release, asked = 0;
  const c = load({ askChoice: () => { asked++; return new Promise((r) => { release = r; }); }, api: async () => D() });
  mount(c, "p");
  const btn = { disabled: false };
  const p1 = c.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, btn);
  assert.strictEqual(btn.disabled, true, "off while the confirm is open");
  await c.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, btn);
  assert.strictEqual(asked, 1, "no second confirm");
  release("cancel");
  await p1;
  assert.strictEqual(btn.disabled, false, "back after Cancel");
  // A row with no override leaves its button alone.
  await c.cameHomeOverride("p", { branch: "q", reason: "refused" }, btn);
  assert.strictEqual(btn.disabled, false);
});

test("camehome.js has no innerHTML and index.html loads it before keptview.js and profilepage.js", () => {
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(SRC.replace(/\/\/.*$/gm, "")), "no markup from a string");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("camehome.js") > 0);
  assert.ok(at("camehome.js") < at("keptview.js") && at("camehome.js") < at("profilepage.js"));
});

// #414 spec §8: the project page's "Came home (N)" tab counts the box/* branches of the last read of that project.
test("cameHomeCount: the branches of the last read of that project; null before it, for another project, or after a refused read", async () => {
  const c = load({ api: async () => D() });
  assert.strictEqual(c.cameHomeCount("p"), null, "nothing read yet");
  await c.cameHomeReload("p");
  assert.strictEqual(c.cameHomeCount("p"), D().branches.length);
  assert.strictEqual(c.cameHomeCount("q"), null, "another project's");
  assert.strictEqual(c.cameHomeCount(""), null);
  const empty = load({ api: async () => Object.assign(D(), { branches: [] }) });
  await empty.cameHomeReload("p");
  assert.strictEqual(empty.cameHomeCount("p"), 0, "nothing waiting is a count");
  const refused = load({ api: async () => { throw Object.assign(new Error("not a copy"), { status: 409 }); } });
  await refused.cameHomeReload("p");
  assert.strictEqual(refused.cameHomeCount("p"), null);
});

test("cameHomeReload tells the project page's tab to repaint its count, when the page has one", async () => {
  let painted = 0;
  const c = load({ api: async () => D(), pfvCameTabPaint: () => { painted++; } });
  mount(c, "p");
  await c.cameHomeReload("p");
  assert.ok(painted >= 1);
  const bare = load({ api: async () => D() });
  await assert.doesNotReject(bare.cameHomeReload("p"), "no page tab: nothing to tell");
});

const ED = (edited, more) => HFB(undefined, Object.assign({ edited }, more));

test("a waiting row says N scripts edited and one click opens the panel at that branch", async () => {
  const d = dHF([
    ED({ count: 3, rows: ["a.sh", "b.sh", "c.sh"] }),
    ED({ count: 2 }, { branch: "rec", record: "rec7" }),
    ED({ count: 0 }, { branch: "none" }),
    HFB(undefined, { branch: "absent" }),
  ]);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const rows = cls(host, "pfv-came-row");
  const eds = cls(host, "pfv-came-edited");
  assert.strictEqual(eds.length, 2, "none for a count of 0 or no edited");
  assert.deepStrictEqual(eds.map((b) => b.textContent), ["3 scripts edited", "2 scripts edited"]);
  assert.strictEqual(eds[0].tag, "button");
  assert.strictEqual(eds[0].attrs["aria-label"], "Review the 3 scripts box/feat edited");
  assert.ok(cls(rows[0], "pfv-came-line")[0].all((n) => n === eds[0]).length === 1, "in the row's text line");
  assert.strictEqual(cls(rows[2], "pfv-came-edited").length, 0);
  eds[0].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened.at(-1))), { profile: "p", branch: "feat", of: "/r" });
  eds[1].onclick();
  assert.strictEqual(c.g.opened.at(-1), "rec7", "a branch with a hand-back record opens that record");
});

test("one edited script reads '1 script edited'", async () => {
  const c = load({ api: async () => dHF(ED({ count: 1, rows: ["a.sh"] })) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const e = cls(host, "pfv-came-edited")[0];
  assert.strictEqual(e.textContent, "1 script edited");
  assert.strictEqual(e.attrs["aria-label"], "Review the 1 script box/feat edited");
});

test("an edited error shows as a line under the row, never as a count", async () => {
  const c = load({ api: async () => dHF(ED({ count: 0, error: "Could not tell which scripts were only edited." })) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.strictEqual(cls(host, "pfv-came-edited").length, 0);
  const errs = cls(host, "pfv-came-host-err");
  assert.deepStrictEqual(errs.map((e) => e.textContent), ["Could not tell which scripts were only edited."]);
  assert.ok(!/ 0 scripts/.test(host.textContent));
});

test("an edited error line is the words alone: Review changes is the row's one way into the panel, with or without a record (#426)", async () => {
  const d = dHF([
    ED({ count: 0, error: "Could not tell which scripts were only edited." }),
    ED({ count: 0, error: "Could not tell which scripts were only edited." }, { branch: "rec", record: "rec7" }),
    ED({ count: 0, error: "Could not tell which scripts were only edited." }, { branch: "hr", host_files: { count: 1, rows: [{ path: "CLAUDE.md", kind: "agent" }] } }),
  ]);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const rows = cls(host, "pfv-came-row");
  for (const r of rows) {
    const errLine = cls(r, "pfv-came-host").find((x) => cls(x, "pfv-came-host-err").length);
    assert.ok(errLine, "the error is said");
    assert.strictEqual(cls(errLine, "pfv-link").length, 0, "no second control for the panel Review changes already opens");
    assert.strictEqual(cls(errLine, "pfv-came-host-err")[0].textContent, "Could not tell which scripts were only edited.");
  }
  assert.strictEqual(cls(rows[0], "pfv-link").length, 0, "a row with no record has no other Review link");
  assert.strictEqual(cls(rows[0], "btn").filter((b) => b.textContent === "Review changes").length, 1);
});

test("nothing deleted: the toast says so, not 'Deleted 0'", async () => {
  const c = loadDel(() => ({ deleted: [], kept: [{ branch: "b", why: "moved" }, { branch: "x", why: "is checked out" }] }));
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  await buttons(host)[0].onclick();
  assert.deepStrictEqual(c.g.toasts, [["Nothing deleted · 2 kept: box/b moved, box/x is checked out", ""]]);
  const c2 = loadDel(() => ({ deleted: [], kept: [] }));
  const host2 = mount(c2, "p");
  await c2.cameHomeReload("p");
  await buttons(host2)[0].onclick();
  assert.deepStrictEqual(c2.g.toasts, [["Nothing deleted", ""]]);
});

test("worktrees_unknown: the page does not say 'checked out', says it could not read them, and offers no Delete", () => {
  const d = { repo: "/r", base: "main", branches: [], worktrees_unknown: true, on_base: [OB("merged", "a", { checked_out: true }), OB("merged", "b", { checked_out: true })] };
  const m = C.cameHomeModel(d).onBase.merged;
  assert.strictEqual(m.kept, "CuliBox could not read your repo's worktrees, so nothing is offered for delete. Open the tab again.");
  assert.strictEqual(m.count, 0);
  assert.deepStrictEqual(m.deletable, []);
  // even an entry the server forgot to mark is not offered while the worktrees are unknown
  const d2 = Object.assign({}, d, { on_base: [OB("merged", "a")] });
  assert.strictEqual(C.cameHomeModel(d2).onBase.merged.count, 0);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  return c.cameHomeReload("p").then(() => {
    assert.strictEqual(buttons(host).length, 0, "no Delete button");
    assert.ok(!host.textContent.includes("checked out") && host.textContent.includes("could not read your repo"));
  });
});
