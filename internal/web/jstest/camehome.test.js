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
  merged: ["old"], prune: "git -C /r branch -d box/old",
});

test("cameHomeModel: rows, flags, the merged line and the note", () => {
  const m = C.cameHomeModel(D());
  assert.strictEqual(m.title, "Came home");
  assert.strictEqual(m.note, "box/* branches in /r with commits that are not on main. Review them in your repo. CuliBox does not merge them unless this profile merges work home.");
  assert.strictEqual(m.rows.length, 1);
  const r = m.rows[0];
  assert.deepStrictEqual([r.name, r.aheadText, r.flaggedText], ["box/feat", "2 commits not on main", "1 file flagged"]);
  assert.deepStrictEqual([r.branch, r.ahead, r.review, r.flagged, r.record], ["feat", 2, "git -C /r log -p main..box/feat", 1, "r1"]);
  assert.deepStrictEqual(m.merged, { text: "1 box/* branch is already on main.", prune: "git -C /r branch -d box/old" });
  assert.strictEqual(m.empty, "");
  assert.deepStrictEqual([m.error, m.cut, m.returning, m.last], ["", "", "", ""]);
});

test("cameHomeModel: plurals, no flag text for 0 flagged, a base other than main", () => {
  const d = { repo: "/r", base: "dev", branches: [{ branch: "a", ahead: 1, review: "x", flagged: 0 }, { branch: "b", ahead: 3, review: "y", flagged: 2 }], merged: ["p", "q"], prune: "z" };
  const m = C.cameHomeModel(d);
  assert.deepStrictEqual(m.rows.map((r) => [r.aheadText, r.flaggedText]), [["1 commit not on dev", ""], ["3 commits not on dev", "2 files flagged"]]);
  assert.strictEqual(m.merged.text, "2 box/* branches are already on dev.");
});

test("cameHomeModel: null, empty, error, cut, returning and the last return that did not run", () => {
  assert.strictEqual(C.cameHomeModel(null), null);
  assert.strictEqual(C.cameHomeModel(undefined), null);
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [], merged: [] });
  assert.strictEqual(none.empty, "Nothing waiting: no box/* branch has commits that are not on main.");
  assert.strictEqual(none.merged, null);
  const err = C.cameHomeModel({ repo: "", base: "", branches: [], merged: [], error: "no base branch" });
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
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [], merged: [], skipped: 2 });
  assert.strictEqual(none.skipped, "2 box/* branches with names CuliBox does not use are not listed.");
  assert.strictEqual(none.empty, "");
  assert.strictEqual(C.cameHomeModel(Object.assign(D(), { skipped: 1 })).skipped, "1 box/* branch with a name CuliBox does not use is not listed.");
  assert.strictEqual(C.cameHomeModel(D()).skipped, "");
});

test("cameHomeModel: a merged list with no prune command offers none; an unusable row is left out", () => {
  const m = C.cameHomeModel({ repo: "/r", base: "main", branches: [{ branch: "" }, null, { branch: "ok", ahead: 1, review: "r" }], merged: ["old"] });
  assert.strictEqual(m.rows.length, 1);
  assert.strictEqual(m.merged.prune, "");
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
  vm.runInContext(fs.readFileSync(path.join(STATIC, "invisiblechars.js"), "utf8") + "\n" + SRC + "\n;this.__c = { cameHomeHost, cameHomeReload, cameHomeBringHome, cameHomeState, cameHomeDraw, cameHomeModel, cameHomeCount };", ctx);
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
  assert.deepStrictEqual(labels, ["Review", "Copy review command", "Copy review command", "Copy prune command"]);
  assert.ok(!labels.some((l) => /merge/i.test(l)), "no merge control");
  assert.ok(!all.some((n) => n.tag === "a"), "no link out");
  buttons(host)[1].onclick();
  buttons(host)[2].onclick();
  buttons(host)[3].onclick();
  assert.deepStrictEqual(c.g.copied, [d.branches[0].review, d.branches[1].review, "git -C /r branch -d box/old"]);
  assert.deepStrictEqual(c.g.toasts, [["Command copied", ""], ["Command copied", ""], ["Command copied", ""]]);
  buttons(host)[0].onclick();
  assert.deepStrictEqual(c.g.opened, ["r1"], "Review opens the hand-back record");
  assert.ok(host.textContent.includes("git refuses any branch that is not merged into the branch you have checked out."));
});

test("a copy that fails says what to do, as an error", async () => {
  const c = load({ api: async () => D(), copyText(t, done) { done(false); } });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  buttons(host)[1].onclick();
  assert.deepStrictEqual(c.g.toasts, [["Could not copy. Select the command and copy it.", "error"]]);
});

test("the section says when the list is cut, when a return runs, and why the last one did not", async () => {
  const c = load({ api: async () => Object.assign(D(), { cut: true, skipped: 1, returning: true, last: { at: "t", skipped: "deferred" } }), setTimeout: () => 0 });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(cls(host, "pfv-came-status").map((n) => n.textContent), ["Showing the first 50.", "1 box/* branch with a name CuliBox does not use is not listed.", "Bringing work home…", "Last Bring work home did not run: it ran out of time. Try again."]);
});

test("a repo with nothing waiting says so, and an error is shown as the server worded it", async () => {
  const c = load({ api: async () => ({ repo: "/r", base: "main", branches: [], merged: [] }) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(cls(host, "pfv-came-msg").map((n) => n.textContent), ["Nothing waiting: no box/* branch has commits that are not on main."]);
  const e = load({ api: async () => ({ repo: "", base: "", branches: [], merged: [], error: "<b>no base</b>" }) });
  const eh = mount(e, "p");
  await e.cameHomeReload("p");
  assert.deepStrictEqual(cls(eh, "pfv-came-err").map((n) => n.textContent), ["<b>no base</b>"]);
  assert.ok(!eh.all((n) => n.tag === "b").length);
});

// --- the guard's list on a row (#405) ------------------------------------------------------------

const HFB = (host_files, more) => Object.assign({ branch: "feat", ahead: 2, review: "git -C /r log -p main..box/feat", flagged: 0, record: "", host_files }, more);
const dHF = (b) => ({ repo: "/r", base: "main", branches: Array.isArray(b) ? b : [b], merged: [] });

test("cameHomeModel: host files become a line with the count and at most 3 paths; none and no error is no line", () => {
  const rows = (b) => C.cameHomeModel(dHF(b)).rows[0];
  const some = rows(HFB({ rows: [{ path: "CLAUDE.md", kind: "agent" }, { path: ".mcp.json", kind: "mcp" }, { path: ".envrc", kind: "env" }], count: 5 }));
  assert.deepStrictEqual(some.host, { text: "Runs on the host by itself: 5", paths: ["CLAUDE.md", ".mcp.json", ".envrc"], error: "" });
  const four = rows(HFB({ rows: [1, 2, 3, 4].map((i) => ({ path: "p" + i, kind: "agent" })), count: 4 }));
  assert.deepStrictEqual(four.host.paths, ["p1", "p2", "p3"], "never more than 3 buttons");
  assert.strictEqual(rows(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 })).host.text, "Runs on the host by itself: 1");
  for (const hf of [{ rows: [], count: 0 }, undefined, null, "x", {}]) assert.strictEqual(rows(HFB(hf)).host, null, JSON.stringify(hf));
  const err = rows(HFB({ rows: [], count: 0, error: "did not finish in time; open the page again" }));
  assert.deepStrictEqual(err.host, { text: "", paths: [], error: "did not finish in time; open the page again" });
  const bad = rows(HFB({ rows: [{ path: "" }, null, { kind: "x" }, { path: "ok", kind: "x" }], count: 1 }));
  assert.deepStrictEqual(bad.host.paths, ["ok"]);
});

test("the row draws 'Runs on the host by itself: N', the path buttons carrying data-hf-path, and Review for that branch", async () => {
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
  const first = lines[0];
  assert.strictEqual(cls(first, "pfv-came-host-t")[0].textContent, "Runs on the host by itself: 2");
  const paths = cls(first, "pfv-came-hf");
  assert.deepStrictEqual(paths.map((b) => b.tag), ["button", "button"]);
  assert.deepStrictEqual(paths.map((b) => b.attrs["data-hf-path"]), [evil, "CLAUDE.md"]);
  assert.deepStrictEqual(paths.map((b) => b.textContent), [evil, "CLAUDE.md"], "the path is the plain text of the button");
  assert.ok(first.all((n) => n.tag === "img").length === 0);
  const review = buttons(first).filter((b) => b.textContent === "Review");
  assert.strictEqual(review.length, 1);
  assert.strictEqual(review[0].attrs["aria-label"], "Review the files of box/feat that run on the host by themselves");
  review[0].onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened)), [{ profile: "p", branch: "feat", of: "/r" }], "no record needed: a profile and branch selection");
  assert.strictEqual(cls(lines[1], "pfv-came-host-err")[0].textContent, "could not list: git failed");
  assert.strictEqual(cls(lines[1], "pfv-came-hf").length, 0);
  assert.ok(!/Runs on the host by itself: 0/.test(host.textContent));
  // a branch that has a hand-back record shows ONE Review, the row's own, which opens that record (its panel has the section)
  assert.strictEqual(buttons(lines[2]).filter((b) => b.textContent === "Review").length, 0, "no second Review on the host-files line");
  const rows = cls(host, "pfv-came-row");
  const mainReview = buttons(rows[3]).filter((b) => b.textContent === "Review");
  assert.strictEqual(mainReview.length, 1, "one Review in the whole row");
  mainReview[0].onclick();
  assert.deepStrictEqual(c.g.opened[1], "rec9");
});

test("a path button opens that file in the viewer by profile and branch, with the base and the way back", async () => {
  const evil = "--output=x\n<img src=x onerror=alert(1)>";
  const d = dHF([
    HFB({ rows: [{ path: evil, kind: "agent" }, { path: "CLAUDE.md", kind: "agent" }], count: 2 }),
    HFB({ rows: [{ path: "x", kind: "env" }], count: 1 }, { branch: "flagged", flagged: 1, record: "rec9" }),
  ]);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const [a, b] = cls(host, "pfv-came-hf");
  a.onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.files)), [{ profile: "p", of: "/r", branch: "feat", base: "main", path: evil, back: { profile: "p", branch: "feat", of: "/r" } }], "the path goes as it is, as data");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.opened)), [], "the panel is not opened by a path click");
  b.onclick();
  assert.strictEqual(c.g.files[1].path, "CLAUDE.md");
  const last = cls(host, "pfv-came-hf")[2];
  last.onclick();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(c.g.files[2])), { profile: "p", of: "/r", branch: "flagged", base: "main", path: "x", back: "rec9" }, "a branch with a record goes back to that record");
});

test("a row with host files keeps its other buttons; the text never says safe or clean", async () => {
  const c = load({ api: async () => dHF(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 })) });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  assert.deepStrictEqual(buttons(host).map((b) => b.textContent), ["Copy review command", "a", "Review"]);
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

test("camehome.js has no innerHTML and index.html loads it before keptview.js and profilepage.js", () => {
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(SRC.replace(/\/\/.*$/gm, "")), "no markup from a string");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("camehome.js") > 0);
  assert.ok(at("camehome.js") < at("keptview.js") && at("camehome.js") < at("profilepage.js"));
});

test("a path with an invisible or direction-changing character is shown with its marker, and opens as the real path", async () => {
  const evil = "docs/CLAUDE\u202E.md\u{E0041}";
  const d = dHF([HFB({ rows: [{ path: evil, kind: "agent" }], count: 1 })]);
  const c = load({ api: async () => d });
  const host = mount(c, "p");
  await c.cameHomeReload("p");
  const [b] = cls(host, "pfv-came-hf");
  assert.strictEqual(b.textContent, "docs/CLAUDE<U+202E>.md<U+E0041>", "text, with each character a visible marker");
  assert.strictEqual(b.attrs["data-hf-path"], evil, "the data attribute and the click carry the real path");
  assert.strictEqual(b.title, "docs/CLAUDE<U+202E>.md<U+E0041>");
  b.onclick();
  assert.strictEqual(c.g.files[0].path, evil);
  assert.ok(b.all((n) => n.tag === "span").every((n) => n.className === "inv-mark"));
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
