"use strict";
// camehome.js: what came home as data (cameHomeModel), its rows, which must put every repo-chosen string on the page as text and offer
// no merge, and the reload / poll / bring-home / delete calls. The rows are looked at on the real page (chpage.js); the page's own
// behaviour (which repo, search, folds, menu, count) is camehomepage.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { chPage, settle } = require("./chpage.js");

const STATIC = path.join(__dirname, "..", "static");
const SRC = fs.readFileSync(path.join(STATIC, "camehome.js"), "utf8");
// The model reads workhome.js's words as page globals; a node test of this file alone gives them.
Object.assign(globalThis, require("../static/workhome.js"));
const C = require("../static/camehome.js");

const D = () => ({
  repo: "/r", base: "main",
  branches: [{ branch: "feat", ahead: 2, review: "git -C /r log -p main..box/feat", flagged: 1, record: "r1" }],
  on_base: [{ branch: "old", tip: "t1", how: "merged" }],
});

const NOW = new Date(2026, 11, 23, 15, 0, 0);
const at = (days, h = 9) => new Date(2026, 11, 23 - days, h, 0, 0).getTime() / 1000;

test("cameHomeWhen: today, yesterday, days, weeks by the calendar; nothing for a time that is not known", () => {
  const w = (s) => C.cameHomeWhen(s, NOW);
  assert.deepStrictEqual([w(at(0)), w(at(0, 0)), w(at(1, 23)), w(at(2)), w(at(13)), w(at(20)), w(at(21)), w(at(27)), w(at(28)), w(at(200))],
    ["today", "today", "yesterday", "2 days ago", "13 days ago", "20 days ago", "3 weeks ago", "3 weeks ago", "4 weeks ago", "28 weeks ago"]);
  assert.strictEqual(w(at(-3)), "today", "a clock ahead of this one is not 'in 3 days'");
  for (const bad of [0, -5, undefined, null, "1766450000", NaN, Infinity, 1e20]) assert.strictEqual(w(bad), "", String(bad));
});

test("cameHomeModel: a row says its name, its commits and its day; what is not known is not said", () => {
  const d = { repo: "/r", base: "main", branches: [
    { branch: "feat", tip: "t1", when: at(0), details: true, ahead: 12, review: "git -C /r log -p main..box/feat", flagged: 1, record: "r1" },
    { branch: "one", tip: "t2", when: at(13), details: true, ahead: 1 },
    { branch: "old", tip: "t3", when: at(40) },
    { branch: "nodate", tip: "t4", ahead: 3 },
    { branch: "bare" },
  ] };
  const m = C.cameHomeModel(d, NOW);
  assert.deepStrictEqual(m.rows.map((r) => [r.name, r.meta]), [["box/feat", "12 commits · today"], ["box/one", "1 commit · 13 days ago"], ["box/old", "5 weeks ago"], ["box/nodate", "3 commits"], ["box/bare", ""]]);
  const r = m.rows[0];
  assert.deepStrictEqual([r.branch, r.tip, r.ahead, r.review, r.flagged, r.flaggedText, r.record, r.blocked], ["feat", "t1", 12, "git -C /r log -p main..box/feat", 1, "1 file flagged for your review", "r1", ""]);
  assert.deepStrictEqual([m.empty, m.error, m.returning, m.last, m.status], ["", "", "", "", []]);
  assert.deepStrictEqual(m.deleted, { rows: [], title: "", error: "" }, "an answer with no deleted list is one with nothing deleted");
});

test("cameHomeModel: the server's order is kept, and a branch named twice is one row", () => {
  const m = C.cameHomeModel({ repo: "/r", base: "main", branches: [{ branch: "b", when: at(5) }, { branch: "a", when: at(1) }, { branch: "b", when: at(0) }] }, NOW);
  assert.deepStrictEqual(m.rows.map((r) => r.branch), ["b", "a"]);
});

test("cameHomeModel: deleted branches, one row per branch and tip, and the sentence when the list cannot be read", () => {
  const m = (deleted, more) => C.cameHomeModel(Object.assign({ repo: "/r", base: "main", branches: [], deleted }, more), NOW).deleted;
  const iso = (d) => new Date(at(d) * 1000).toISOString();
  const two = m([{ branch: "a", tip: "t1", at: iso(0) }, { branch: "a", tip: "t2", at: iso(3) }, { branch: "a", tip: "t2", at: iso(3) }, { branch: "", tip: "x" }, { branch: "notip" }, null]);
  assert.deepStrictEqual(two.rows.map((r) => [r.name, r.tip, r.text]), [["box/a", "t1", "Deleted today"], ["box/a", "t2", "Deleted 3 days ago"]]);
  assert.strictEqual(two.title, "2 deleted branches are not brought back");
  assert.strictEqual(m([{ branch: "a", tip: "t1", at: "not a date" }]).title, "1 deleted branch is not brought back");
  assert.strictEqual(m([{ branch: "a", tip: "t1", at: "not a date" }]).rows[0].text, "Deleted");
  assert.deepStrictEqual(m([], { deleted_error: "The deleted list cannot be read." }), { rows: [], title: "", error: "The deleted list cannot be read." });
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

test("cameHomeModel: same-changes entries are a row each, with what stands in the way of a delete", () => {
  const d = { repo: "/r", base: "dev", branches: [], on_base: [OB("merged", "m"), OB("same-changes", "s"), OB("same-changes", "c", { checked_out: true }), OB("same-changes", "f", { flagged: 2 })] };
  const same = C.cameHomeModel(d).onBase.same;
  assert.deepStrictEqual(same.map((r) => [r.name, r.tip, r.text, r.blocked, r.flaggedText, r.same]), [
    ["box/s", "tip-s", "Same changes are on dev under other commits.", "", "", true],
    ["box/c", "tip-c", "Same changes are on dev under other commits.", "checked out in your repo", "", true],
    ["box/f", "tip-f", "Same changes are on dev under other commits.", "", "2 files flagged for your review", true]]);
  const none = C.cameHomeModel({ repo: "/r", base: "main", branches: [] }).onBase;
  assert.deepStrictEqual([none.merged, none.same], [null, []], "no on_base at all");
});

test("cameHomeModel: the lines under the list, each on its own", () => {
  const s = (x) => C.cameHomeModel(Object.assign(D(), x)).status;
  assert.deepStrictEqual(s({ unchecked: 3 }), ["3 branches are still being checked against main; they are listed as waiting for now. Open the page again in a moment."]);
  assert.deepStrictEqual(s({ unchecked: 1 }), ["1 branch is still being checked against main; it is listed as waiting for now. Open the page again in a moment."]);
  assert.deepStrictEqual(s({ too_large: 1 }), ["1 branch is too large to check against main; it is listed as waiting."]);
  assert.deepStrictEqual(s({ too_large: 2 }), ["2 branches are too large to check against main; they are listed as waiting."]);
  assert.deepStrictEqual(s({ cut: true }), ["Showing the 500 newest."]);
  assert.deepStrictEqual(s({ skipped: 1 }), ["1 box/* branch with a name CuliBox does not use is not listed."]);
  assert.deepStrictEqual(s({ skipped: 2 }), ["2 box/* branches with names CuliBox does not use are not listed."]);
  assert.deepStrictEqual(s({ unchecked: 0, too_large: 0, skipped: 0, cut: false }), []);
  const unknown = "CuliBox could not read your repo's worktrees, so nothing is offered for delete. Open the page again.";
  assert.deepStrictEqual(s({ worktrees_unknown: true, on_base: [] }), [unknown]);
  assert.deepStrictEqual(s({ worktrees_unknown: true }), [], "the merged line says it already");
});

test("a Bring it back that did not work says the server's sentence, with nothing around it", () => {
  const last = { at: "2026-12-23T10:00:00Z", back: "fix/a", error: "box/fix/a is not in demo's copy any more. The work is not in any copy." };
  const m = C.cameHomeModel({ base: "main", branches: [], last });
  assert.strictEqual(m.last, last.error);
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

test("cameHomeModel: with branches left out for their name, the page does not claim nothing is waiting", () => {
  assert.strictEqual(C.cameHomeModel({ repo: "/r", base: "main", branches: [], skipped: 2 }).empty, "");
});

test("cameHomeModel: an unusable row or on_base entry is left out", () => {
  const m = C.cameHomeModel({ repo: "/r", base: "main", branches: [{ branch: "" }, null, { branch: "ok", ahead: 1, review: "r" }], on_base: [null, { branch: "", how: "merged", tip: "t" }, { branch: "x", how: "merged" }, { branch: "y", how: "other", tip: "t" }, OB("merged", "good")] });
  assert.strictEqual(m.rows.length, 1);
  assert.deepStrictEqual(m.onBase.merged.deletable, [{ branch: "good", tip: "tip-good" }], "no tip, no delete");
  assert.strictEqual(m.onBase.merged.text, "2 box/* branches are merged into main.", "a merged entry without a tip is still merged, but cannot be deleted");
  assert.deepStrictEqual(m.onBase.same, []);
});

// --- not home -------------------------------------------------------------------------------------

test("cameHomeNotHome: a plain return's branches carry no fix text, a not-ff beside them has its own Overwrite, and too-large names no action", () => {
  const mk = (branches, more) => C.cameHomeNotHome({ name: "gitops-clone", clone_of: "/r", not_home: Object.assign({ base: "main", branches }, more) });
  const mixed = mk([{ branch: "a", reason: "off" }, { branch: "b", reason: "deferred" }, { branch: "c", reason: "not-ff" }]);
  assert.strictEqual(mixed.bring, true, "the button is drawn even with a not-ff row: the return only fast-forwards, so it cannot overwrite box/c");
  assert.deepStrictEqual(mixed.rows.map((r) => [r.fix, r.over]), [["", ""], ["", ""], ["", "Overwrite box/c\u2026"]]);
  assert.deepStrictEqual(mixed.rows[2].nh, { branch: "c", reason: "not-ff" }, "the entry rides along for the confirm");
  const refused = mk([{ branch: "r", reason: "refused", overridable: true }, { branch: "q", reason: "refused" }]);
  assert.deepStrictEqual(refused.rows.map((r) => [r.over, r.fix]), [
    ["Bring home anyway\u2026", "Rebase it in the box onto origin/main, or bring it home anyway after checking it."],
    ["", "Rebase it in the box onto origin/main."]]);
  assert.strictEqual(refused.bring, false, "an override is not the plain return's button");
  const big = mk([{ branch: "t", reason: "too-large" }]);
  assert.deepStrictEqual([big.rows[0].over, big.rows[0].fix], ["", "Over 512 MiB. Make the branch smaller in the box (drop large files from its commits), then Bring work home now."]);
  assert.strictEqual(globalThis.notHomeFix("gitops-clone", "main", { branch: "t", reason: "too-large" }, false), big.rows[0].fix, "the phone says the same");
  assert.strictEqual(mk([{ branch: "c", reason: "not-ff" }]).bring, false, "nothing a button could bring");
  for (const reason of ["too-large", "checked-out", "name"]) assert.strictEqual(mk([{ branch: "c", reason }]).bring, true, reason + ": its fix text points at Bring work home now");
  assert.ok(!/clone fetch|allow-old-history/.test(JSON.stringify([mixed, refused, big])), "no typed command");
});

test("cameHomeNotHome: today's reason text, the server's detail without the CLI's lead, and nothing for a project with all its work home", () => {
  const nh = { base: "master", branches: [{ branch: "fix-drift", reason: "not-ff" }, { branch: "bump", reason: "checked-out", detail: "checked out at /home/you/work/k8s-gitops" }, { branch: "r", reason: "refused", detail: "clone fetch: refusing r: no shared history." }] };
  const m = C.cameHomeNotHome({ name: "p", clone_of: "/r", not_home: nh });
  assert.deepStrictEqual(m.rows.map((r) => [r.why, r.detail]), [
    ["box/fix-drift on the host has commits this branch lacks", ""],
    ["box/bump is checked out in your repo, so it did not move", "checked out at /home/you/work/k8s-gitops"],
    ["the host refused the history of box/r", "refusing r: no shared history."]]);
  assert.deepStrictEqual([m.name, m.label, m.title], ["p", "3 branches not home", globalThis.notHomeTitle(nh)]);
  for (const none of [undefined, null, { base: "main", branches: [] }]) assert.strictEqual(C.cameHomeNotHome({ name: "p", not_home: none }), null);
});

// --- the rows, on the page ------------------------------------------------------------------------

// page(d, more): the Came home page of project p, open, its GET .../branches answered by d (a value or a function).
async function page(d, more) {
  const o = more || {};
  const t = chPage({
    profiles: o.profiles,
    api: (u, op) => {
      if (op && op.method === "POST") return o.post ? o.post(u, op) : {};
      if (/\/branches$/.test(u)) return typeof d === "function" ? d(u) : d;
      return u === "/api/came-home" ? { repos: [] } : { stores: [] };
    },
  });
  Object.assign(t.box, o.box);
  await t.open("p");
  t.gets = () => t.box.calls.filter((u) => /\/branches$/.test(u)).length;
  return t;
}
const FEAT = (more) => Object.assign({ branch: "feat", tip: "t1", details: true, host_files: { rows: [], count: 0 }, ahead: 2, review: "git -C /r log -p main..box/feat", flagged: 0, record: "" }, more);
const LIST = (b, more) => Object.assign({ repo: "/r", base: "main", branches: Array.isArray(b) ? b : [b], on_base: [] }, more);
const texts = (nodes) => nodes.map((n) => n.textContent);

test("names and reasons are text, there is no merge control and no link out, and the copied command is the server's", async () => {
  const evil = "<img src=x onerror=alert(1)>";
  const t = await page(LIST([FEAT({ record: "r1", flagged: 1 }), { branch: evil, tip: "t2", ahead: 1, review: "git -C '/r' log -p main..'box/" + evil + "'" }],
    { on_base: [OB("merged", "old"), OB("same-changes", evil + "s")], deleted: [{ branch: evil + "d", tip: "t", at: "" }], deleted_error: "<b>no</b>" }));
  for (const tag of ["img", "script", "b", "a"]) assert.strictEqual(t.body().querySelectorAll(tag).length, 0, "no <" + tag + "> made from a name");
  assert.deepStrictEqual(t.names(), ["box/feat", "box/" + evil, "box/" + evil + "s", "box/" + evil + "d"], "the names are on the page as characters");
  assert.ok(!t.btns().some((b) => /merge|prune/i.test(b.textContent)), "no merge control and no prune command");
  t.openMenu(evil);
  assert.strictEqual(t.menu().querySelectorAll("img").length, 0);
  t.item("Copy review command").click();
  assert.deepStrictEqual(t.box.copied, ["git -C '/r' log -p main..'box/" + evil + "'"]);
  assert.deepStrictEqual(t.box.toasts.map((x) => x.slice(0, 2)), [["Command copied", ""]]);
});

test("every waiting row has the one Review button, which opens the panel at that branch, and the ⋯ for the rest (#426)", async () => {
  const t = await page(LIST([FEAT({ record: "r1", flagged: 1 }), FEAT({ branch: "bare", tip: "", review: "" })]));
  assert.deepStrictEqual(t.rows().map((r) => t.btns(r).map((b) => b.textContent)), [["Review", ""], ["Review"]], "nothing to offer, no empty menu");
  const [first, second] = t.rows();
  assert.strictEqual(t.ctl("review", first).className, "btn btn-sm");
  assert.strictEqual(t.ctl("review", first).getAttribute("aria-label"), "Review the changes of box/feat");
  assert.strictEqual(t.ctl("more", first).getAttribute("aria-label"), "More actions for box/feat");
  t.ctl("review", second).click();
  t.ctl("review", first).click();
  assert.deepStrictEqual(t.box.opened, [{ profile: "p", branch: "bare", of: "/r" }, { profile: "p", branch: "feat", of: "/r" }], "the panel at the branch, also for a row with a record");
});

test("flagged files are the one amber text of a row; the host-run line is a grey link to the panel (#424)", async () => {
  const evil = "--output=x\n<img src=x onerror=alert(1)>";
  const t = await page(LIST([
    FEAT({ flagged: 2, host_files: { rows: [{ path: evil, kind: "agent" }, { path: "CLAUDE.md", kind: "agent" }], count: 2 } }),
    FEAT({ branch: "quiet", host_files: { rows: [], count: 0 } }),
    FEAT({ branch: "broken", host_files: { rows: [], count: 0, error: "could not list: git failed" } }),
  ]));
  const [a, b, c] = t.rows();
  assert.deepStrictEqual(texts(t.cls("ch-meta", a)), ["2 commits · 2 files flagged for your review · Runs on the host by itself: 2"]);
  assert.deepStrictEqual(texts(t.cls("ch-flag")), ["2 files flagged for your review"]);
  const link = t.cls("ch-hostrun", a)[0];
  assert.ok(!/flag|warn|err/.test(link.className), "not amber: " + link.className);
  assert.ok(!a.textContent.includes("onerror"), "the paths are in the panel, not on the row");
  link.click();
  await settle();
  assert.deepStrictEqual(t.box.opened, [{ profile: "p", branch: "feat", of: "/r" }]);
  assert.strictEqual(t.cls("ch-hostrun", b).length, 0, "no line for nothing");
  assert.deepStrictEqual(texts(t.cls("ch-err", c)), ["could not list: git failed"], "an error is a sentence, not a count of 0");
  assert.strictEqual(t.cls("ch-hostrun", c).length, 0);
  assert.doesNotMatch(t.body().textContent, /\b(clean|safe|no threats)\b/i);
});

test("a row whose files were never checked says so in grey, whatever else it says: never amber, never silent", async () => {
  const NOT = "files not checked, open Review";
  const none = { rows: [], count: 0 };
  const t = await page(LIST([
    FEAT({ branch: "checked" }),
    FEAT({ branch: "past-50", details: false, host_files: undefined, ahead: 0, when: undefined }),
    FEAT({ branch: "said-no", details: false, host_files: none }),
    FEAT({ branch: "neither", details: undefined, host_files: undefined }),
    FEAT({ branch: "not-asked", details: true, host_files: undefined }),
    FEAT({ branch: "older-server", details: undefined, host_files: none }),
    FEAT({ branch: "odd", details: "true", host_files: "none" }),
    FEAT({ branch: "flagged", details: false, host_files: undefined, flagged: 1 }),
  ]));
  t.cls("ch-fold")[0].click();
  const meta = (b) => texts(t.cls("ch-meta", t.row(b)));
  assert.deepStrictEqual(meta("checked"), ["2 commits"]);
  assert.deepStrictEqual(meta("older-server"), ["2 commits"], "it was checked: the list is there");
  assert.deepStrictEqual(meta("past-50"), [NOT], "also when it is all the row has to say");
  for (const b of ["said-no", "neither", "not-asked", "odd"]) assert.deepStrictEqual(meta(b), ["2 commits · " + NOT], b);
  assert.deepStrictEqual(meta("flagged"), ["2 commits · 1 file flagged for your review · " + NOT]);
  assert.deepStrictEqual(texts(t.cls("ch-flag")), ["1 file flagged for your review"], "the words are not in the amber part");
  assert.strictEqual(t.body().querySelectorAll("span").filter((n) => n.textContent === NOT && n.className !== "").length, 0, "grey: the line's own colour");
  t.ctl("review", t.row("past-50")).click();
  assert.deepStrictEqual(t.box.opened, [{ profile: "p", branch: "past-50", of: "/r" }], "Review is where they are checked");
  t.type("past-50");
  assert.deepStrictEqual(meta("past-50"), [NOT], "a search result says it too");
});

test("scripts the box edited: one click to the review of the record, or of the branch without one (#420)", async () => {
  const t = await page(LIST([
    FEAT({ edited: { count: 3 } }), FEAT({ branch: "rec", record: "rec7", edited: { count: 1 } }), FEAT({ branch: "none", edited: { count: 0 } }),
    FEAT({ branch: "bad", edited: { count: 0, error: "Could not tell which scripts were only edited." } }),
  ]));
  const link = (b) => t.ctl("edited", t.row(b));
  assert.deepStrictEqual([link("feat").textContent, link("rec").textContent], ["3 scripts edited", "1 script edited"]);
  assert.strictEqual(link("rec").getAttribute("aria-label"), "Review the 1 script box/rec edited");
  assert.ok(!link("none") && !link("bad"));
  assert.deepStrictEqual(texts(t.cls("ch-err", t.row("bad"))), ["Could not tell which scripts were only edited."]);
  link("feat").click();
  link("rec").click();
  assert.deepStrictEqual(t.box.opened, [{ profile: "p", branch: "feat", of: "/r" }, "rec7"]);
});

test("merged branches: one line, why some stay, and one Delete for those that may go", async () => {
  const t = await page(LIST([], { on_base: [OB("merged", "a"), OB("merged", "b", { checked_out: true }), OB("merged", "e")], on_base_cut: true }));
  const card = t.cls("ch-card").find((c) => t.cls("ch-h", c).length);
  assert.strictEqual(t.cls("ch-h", card)[0].textContent, "Already on main");
  assert.strictEqual(t.cls("ch-line", card)[0].textContent, "3 box/* branches are merged into main.");
  assert.deepStrictEqual(texts(t.cls("ch-meta", card)), ["1 is checked out, so it is kept.", "Showing the first 500; the rest show after these are deleted."]);
  const del = t.btn("Delete them…", card);
  assert.strictEqual(del.getAttribute("aria-label"), "Delete them… 2 merged box/* branches");
  assert.strictEqual(t.cls("ch-msg")[0].textContent, "Nothing waiting: no box/* branch has work that is not on main.", "and the list still says nothing waits");
  const one = await page(LIST([], { on_base: [OB("merged", "a")] }));
  assert.ok(one.btn("Delete it…"));
  const kept = await page(LIST([], { on_base: [OB("merged", "a", { checked_out: true })] }));
  assert.strictEqual(kept.btns().length, 0, "all kept: the line and the reason, no button");
});

test("same changes under other commits: a row each, with its own way out", async () => {
  const t = await page(LIST([], { on_base: [OB("same-changes", "s"), OB("same-changes", "f", { flagged: 1 }), OB("same-changes", "c", { checked_out: true }), { branch: "notip", how: "same-changes" }] }));
  assert.deepStrictEqual(t.rows().map((r) => [t.cls("ch-meta", r).map((x) => x.textContent).join("|"), t.btns(r).map((b) => b.textContent).join("|")]), [
    ["Same changes are on main under other commits.", "Delete…"],
    ["Same changes are on main under other commits. · 1 file flagged for your review", "Review flags first"],
    ["Same changes are on main under other commits.|It stays: checked out in your repo.", ""],
    ["Same changes are on main under other commits.", ""]]);
  t.btn("Review flags first").click();
  assert.deepStrictEqual(t.box.opened, [{ cloneOf: "/r" }], "no record is named: every flagged file of the repo");
  assert.deepStrictEqual(t.box.posts, []);
});

test("worktrees_unknown: the page does not say 'checked out', says it could not read them, and offers no Delete", () => {
  const d = { repo: "/r", base: "main", branches: [], worktrees_unknown: true, on_base: [OB("merged", "a", { checked_out: true }), OB("merged", "b", { checked_out: true })] };
  const m = C.cameHomeModel(d).onBase.merged;
  assert.strictEqual(m.kept, "CuliBox could not read your repo's worktrees, so nothing is offered for delete. Open the page again.");
  assert.strictEqual(m.count, 0);
  assert.deepStrictEqual(m.deletable, []);
  // even an entry the server forgot to mark is not offered while the worktrees are unknown
  const d2 = Object.assign({}, d, { on_base: [OB("merged", "a")] });
  assert.strictEqual(C.cameHomeModel(d2).onBase.merged.count, 0);
  return page(Object.assign({}, d, { branches: [FEAT({ checked_out: true })] })).then((t) => {
    assert.ok(!t.btn("Delete them…"), "no Delete button");
    assert.deepStrictEqual(texts(t.openMenu("feat")), ["Copy review command", "Delete branch… (your repo's worktrees could not be read)"]);
    assert.ok(!t.body().textContent.includes("checked out") && t.body().textContent.includes("could not read your repo"));
  });
});

test("cameHomeModel: host files become a line with the count; none and no error is no line", () => {
  const HFB = (host_files) => ({ branch: "feat", host_files });
  const rows = (b) => C.cameHomeModel(LIST(b)).rows[0];
  const some = rows(HFB({ rows: [{ path: "CLAUDE.md", kind: "agent" }, { path: ".mcp.json", kind: "mcp" }, { path: ".envrc", kind: "env" }], count: 5 }));
  assert.deepStrictEqual(some.host, { text: "Runs on the host by itself: 5", error: "" }, "the words are the shared ones; the paths live in the panel");
  assert.strictEqual(rows(HFB({ rows: [{ path: "a", kind: "agent" }], count: 1 })).host.text, "Runs on the host by itself: 1");
  for (const hf of [{ rows: [], count: 0 }, undefined, null, "x", {}]) assert.strictEqual(rows(HFB(hf)).host, null, JSON.stringify(hf));
  const err = rows(HFB({ rows: [], count: 0, error: "did not finish in time; open the page again" }));
  assert.deepStrictEqual(err.host, { text: "", error: "did not finish in time; open the page again" });
  const bad = rows(HFB({ rows: [{ path: "" }, null, { kind: "x" }, { path: "ok", kind: "x" }], count: 1 }));
  assert.strictEqual(bad.host.text, "Runs on the host by itself: 1");
});

// --- Delete the merged ones -------------------------------------------------------------------------

const DEL = () => LIST([], { on_base: [OB("merged", "a"), OB("merged", "b"), OB("merged", "c", { flagged: 1 })] });
const said = (t) => t.box.toasts.map((x) => x.slice(0, 2));
const press = async (t, label) => { t.btn(label).click(); await settle(); };

test("Delete them asks once, naming how many and the repo, POSTs names and tips, and reads the list and the count again", async () => {
  const t = await page(DEL(), { post: () => ({ deleted: ["a", "b"], kept: [] }) });
  const before = t.gets();
  t.box.calls.length = 0;
  await press(t, "Delete them…");
  assert.strictEqual(t.box.asked.length, 1);
  const q = t.box.asked[0];
  assert.deepStrictEqual([q.title, q.confirmLabel, q.danger], ["Delete 2 box/* branches?", "Delete", true]);
  assert.strictEqual(q.body, "They are merged into main, so no work is lost. CuliBox deletes them from /r and records each branch's last commit in its audit log.");
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/delete-branches", { branches: [{ branch: "a", tip: "tip-a" }, { branch: "b", tip: "tip-b" }] }]]);
  assert.deepStrictEqual(said(t), [["Deleted 2 box/* branches", ""]]);
  assert.deepStrictEqual(t.box.calls.sort(), ["/api/came-home", "/api/profiles/p/branches"]);
  assert.strictEqual(before, 1);
});

test("Delete them: Cancel sends nothing and reads nothing; one branch is worded as one", async () => {
  const t = await page(DEL(), { box: { reply: "cancel" } });
  t.box.calls.length = 0;
  await press(t, "Delete them…");
  assert.deepStrictEqual([t.box.posts, t.box.calls, t.box.toasts], [[], [], []]);
  const one = await page(LIST([], { on_base: [OB("merged", "a")] }), { post: () => ({ deleted: ["a"], kept: [] }) });
  await press(one, "Delete it…");
  assert.strictEqual(one.box.asked[0].title, "Delete 1 box/* branch?");
  assert.deepStrictEqual(said(one), [["Deleted 1 box/* branch", ""]]);
});

test("Delete them: what the server kept is named, nothing deleted says so, a refusal is an error; each time the list is read again", async () => {
  const kept = [{ branch: "b", why: "moved" }, { branch: "x", why: "is checked out" }];
  for (const [post, want] of [
    [() => ({ deleted: ["a"], kept }), ["Deleted 1 box/* branch · 2 kept: box/b moved, box/x is checked out", ""]],
    [() => ({ deleted: [], kept }), ["Nothing deleted · 2 kept: box/b moved, box/x is checked out", ""]],
    [() => ({ deleted: [], kept: [] }), ["Nothing deleted", ""]],
    [() => { throw Object.assign(new Error("nothing was deleted"), { status: 409, body: { error: "nothing was deleted" } }); }, ["Delete failed: nothing was deleted", "error"]],
    [() => { throw Object.assign(new Error("check the repo"), { status: 503, body: { error: "check the repo" } }); }, ["check the repo", "error"]],
    [() => { throw new Error("Failed to fetch"); }, ["No answer from CuliBox. The branches may have been deleted; the list is read again.", "error"]],
  ]) {
    const t = await page(DEL(), { post });
    await press(t, "Delete them…");
    assert.deepStrictEqual(said(t), [want]);
    assert.strictEqual(t.gets(), 2, want[0]);
  }
});

// --- Delete one that is not merged (spec C3) -------------------------------------------------------

test("cameHomeDiscardAsk: what is lost, in each case, and Cancel has the focus", () => {
  const ask = (r) => C.cameHomeDiscardAsk(Object.assign({ name: "box/x", base: "main", ahead: 0 }, r));
  const tail = " Its last commit is recorded in Audit; git may keep it for a while, but do not count on it.";
  const three = ask({ ahead: 3 });
  assert.deepStrictEqual(three, { title: "Delete box/x?", body: "It has 3 commits that are not on main. Deleting discards that work." + tail, confirmLabel: "Delete", danger: true, focusCancel: true });
  assert.strictEqual(ask({ ahead: 1 }).body, "It has 1 commit that is not on main. Deleting discards that work." + tail);
  assert.strictEqual(ask({}).body, "It has commits that are not on main. Deleting discards that work." + tail, "a count the server did not give is not made up");
  assert.strictEqual(ask({ same: true, base: "dev" }).body, "Its changes are already on dev under other commits." + tail);
});

// refuse(code, message): the server's refusal.
const refuse = (code, message, status) => () => { throw Object.assign(new Error(message), { status: status || 409, code, body: { error: message, code } }); };
const discard = async (t, branch) => { t.openMenu(branch); t.item("Delete branch…").click(); await settle(); };

test("Delete branch: one confirm, one POST with the tip that was shown, then the list and the count again", async () => {
  let list = LIST([FEAT(), FEAT({ branch: "other", tip: "t2" })]);
  const t = await page(() => list, { post: () => { list = LIST([FEAT({ branch: "other", tip: "t2" })]); return { deleted: true }; } });
  t.box.calls.length = 0;
  await discard(t, "feat");
  assert.strictEqual(t.box.asked.length, 1);
  assert.strictEqual(t.box.asked[0].title, "Delete box/feat?");
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/discard-branch", { branch: "feat", tip: "t1" }]]);
  assert.deepStrictEqual(said(t), [["Deleted box/feat", ""]]);
  assert.deepStrictEqual(t.box.calls.sort(), ["/api/came-home", "/api/profiles/p/branches"]);
  assert.deepStrictEqual(t.names(), ["box/other"]);
});

test("Delete branch: Cancel sends nothing", async () => {
  const t = await page(LIST(FEAT()), { box: { reply: "cancel" } });
  await discard(t, "feat");
  assert.deepStrictEqual([t.box.asked.length, t.box.posts, t.box.toasts], [1, [], []]);
});

test("Delete branch: new work came home while the question was open. The POST has the tip that was shown, never the new one", async () => {
  let list = LIST(FEAT());
  const t = await page(() => list, { post: refuse("moved", "the branch moved") });
  t.box.reply = async () => { list = LIST(FEAT({ tip: "NEW", ahead: 5 })); await t.run("cameHomeReload('p')"); return "confirm"; };
  await discard(t, "feat");
  assert.deepStrictEqual(t.box.posts[0][1], { branch: "feat", tip: "t1" });
  assert.deepStrictEqual(said(t), [["The branch changed. Nothing was deleted.", "error"]]);
  assert.strictEqual(t.gets(), 3, "and the list is read again after the answer");
  assert.ok(t.row("feat").textContent.includes("5 commits"));
});

test("Delete branch: each refusal says what to do or the server's sentence, and the list is read again", async () => {
  for (const [code, msg, status, want] of [
    ["flagged", "x", 409, "It has files flagged for your review. Review them first."],
    ["checked-out", "box/feat is checked out", 409, "Delete failed: box/feat is checked out"],
    ["not-plain", "box/feat is not a plain branch", 409, "Delete failed: box/feat is not a plain branch"],
    ["busy", "a return is running", 409, "Delete failed: a return is running"],
    ["", "the audit log could not be written; nothing was deleted", 500, "Delete failed: the audit log could not be written; nothing was deleted"],
    ["", "the delete did not finish cleanly; check the repo's box/* branches", 503, "the delete did not finish cleanly; check the repo's box/* branches"],
  ]) {
    const t = await page(LIST(FEAT({ record: "" })), { post: refuse(code, msg, status) });
    await discard(t, "feat");
    assert.deepStrictEqual(said(t), [[want, "error"]]);
    assert.strictEqual(t.gets(), 2, want);
    const link = t.box.toasts[0][2];
    assert.strictEqual(!!link, code === "flagged", "only the flagged refusal has a next step to open");
    if (link) { assert.strictEqual(link.label, "Review"); link.run(); assert.deepStrictEqual(t.box.opened, [{ cloneOf: "/r" }]); }
  }
});

// --- a delete whose answer was lost: the result is unknown, and the page never says it failed ---------

const LOST = "No answer from CuliBox. box/feat may have been deleted; the list is read again.";
const HERE = "No answer to the last delete, and the branch is still here.";
const lost = () => { throw new TypeError("Failed to fetch"); };

test("a lost answer: unknown, the list is read again by itself until it can be, and Try again asks again for the same tip", async () => {
  let down = false, posts = 0;
  const t = await page(() => { if (down) throw new TypeError("Failed to fetch"); return LIST([FEAT(), FEAT({ branch: "b2", tip: "t2" })]); },
    { post: () => { posts++; if (posts === 1) { down = true; return lost(); } return { deleted: true }; } });
  await discard(t, "feat");
  assert.deepStrictEqual(said(t), [[LOST, "error"]]);
  assert.ok(!/failed|nothing was deleted/i.test(t.box.toasts[0][0]));
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["No answer from CuliBox. Checking whether it was deleted\u2026"]);
  assert.strictEqual(t.btn("Try again", t.row("feat")), undefined, "not before the list has been read: it may be gone");
  t.ctl("more", t.row("feat")).click();
  assert.strictEqual(t.menu(), null, "nor from the menu");
  t.timer().fn();
  await settle();
  assert.strictEqual(t.gets(), 3, "it asks again while there is no answer");
  assert.strictEqual(t.btn("Try again", t.row("feat")), undefined);
  down = false;
  t.timer().fn();
  await settle();
  assert.strictEqual(t.timer(), null, "one answer is enough");
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["2 commits", HERE]);
  t.btn("Try again", t.row("feat")).click();
  await settle();
  assert.strictEqual(t.box.asked.length, 2, "it discards work, so it asks again");
  assert.deepStrictEqual(t.box.posts.map((p) => p[1]), [{ branch: "feat", tip: "t1" }, { branch: "feat", tip: "t1" }]);
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["2 commits"], "an answer ends it");
});

test("a lost answer to a delete that worked: the row goes, with no Try again anywhere", async () => {
  let list = LIST([FEAT(), FEAT({ branch: "b2", tip: "t2" })]);
  const t = await page(() => list, { post: () => { list = LIST([FEAT({ branch: "b2", tip: "t2" })]); return lost(); } });
  await discard(t, "feat");
  assert.deepStrictEqual([t.names(), t.btn("Try again")], [["box/b2"], undefined]);
  assert.deepStrictEqual(said(t), [[LOST, "error"]]);
  // Brought back later, at the same commit: that delete is over.
  list = LIST([FEAT(), FEAT({ branch: "b2", tip: "t2" })]);
  await t.run("cameHomeReload('p')");
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["2 commits"]);
});

test("Try again answered with moved: the first delete may have worked, so it does not say that nothing was deleted", async () => {
  let post = lost;
  const t = await page(LIST(FEAT()), { post: () => post() });
  await discard(t, "feat");
  post = refuse("moved", "x");
  t.btn("Try again", t.row("feat")).click();
  await settle();
  assert.deepStrictEqual(said(t)[1], ["The branch changed, or the delete before this one worked.", "error"]);
});

test("a lost answer and the branch moved meanwhile: no Try again, it would delete work nobody was asked about", async () => {
  let list = LIST(FEAT());
  const t = await page(() => list, { post: () => { list = LIST(FEAT({ tip: "NEW", ahead: 3 })); return lost(); } });
  await discard(t, "feat");
  assert.deepStrictEqual([texts(t.cls("ch-meta", t.row("feat"))), t.btn("Try again")], [["3 commits"], undefined]);
});

test("a lost answer and files flagged meanwhile: it says so, and the way on is the review", async () => {
  let list = LIST(FEAT());
  const t = await page(() => list, { post: () => { list = LIST(FEAT({ flagged: 1, record: "r1" })); return lost(); } });
  await discard(t, "feat");
  assert.deepStrictEqual([texts(t.cls("ch-meta", t.row("feat")))[1], t.btn("Try again")], [HERE, undefined]);
});

test("a delete does not wait for ever, and a proxy's error page is no answer either", async () => {
  const opts = [];
  for (const err of [Object.assign(new Error("The server did not answer within 30 s."), { timedOut: true }), Object.assign(new Error("Bad Gateway"), { status: 502, body: null })]) {
    const t = await page(LIST(FEAT(), { on_base: [OB("merged", "m"), OB("same-changes", "s")] }), { post: (u, o) => { opts.push(o.timeoutMs); throw err; } });
    await discard(t, "feat");
    assert.deepStrictEqual(said(t), [[LOST, "error"]]);
    await press(t, "Delete it…");
    assert.strictEqual(said(t)[1][0], "No answer from CuliBox. The branch may have been deleted; the list is read again.");
    await press(t, "Delete…");
    assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("s"))), ["Same changes are on main under other commits.", HERE]);
    assert.ok(t.btn("Try again", t.row("s")) && !t.btn("Delete…", t.row("s")));
  }
  assert.ok(opts.length === 6 && opts.every((ms) => ms > 10000 && ms <= 60000), "longer than the server's own 10 s: " + opts);
});

test("the row stops saying Deleting… when the list has been read, not when the count of every repo has", async () => {
  let hold = false;
  const t = await page(LIST(FEAT()), { post: refuse("moved", "x") });
  const answer = t.box.answer;
  t.box.answer = (u, o) => (hold && u === "/api/came-home" ? new Promise(() => {}) : answer(u, o));
  hold = true;
  await discard(t, "feat");
  assert.ok(t.box.calls.filter((u) => u === "/api/came-home").length > 0);
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["2 commits"]);
  assert.strictEqual(t.ctl("more", t.row("feat")).getAttribute("aria-disabled"), null);
});

test("a second press while the first is out asks and sends nothing: the merged delete, Bring work home now, Bring it back", async () => {
  const d = LIST([], { on_base: [OB("merged", "a")], deleted: [{ branch: "d", tip: "t9", at: "" }] });
  for (const find of [(t) => t.btn("Delete it…"), (t) => t.el("camehome-bring"), (t) => t.btn("Bring it back")]) {
    const t = await page(d, { post: () => new Promise(() => {}) });
    const b = find(t);
    b.click();
    await settle();
    b.click();
    await settle();
    assert.strictEqual(b.disabled, true, b.textContent);
    assert.strictEqual(t.box.posts.length, 1, b.textContent);
    assert.ok(t.box.asked.length <= 1, b.textContent);
  }
});

test("a branch being deleted says so on its row, keeps its buttons in place but off, and cannot be deleted twice", async () => {
  let answer;
  const t = await page(LIST([FEAT(), FEAT({ branch: "b2", tip: "t2" })]), { post: () => new Promise((r) => { answer = r; }) });
  await discard(t, "feat");
  const row = t.row("feat");
  assert.deepStrictEqual(texts(t.cls("ch-meta", row)), ["Deleting…"]);
  assert.deepStrictEqual(t.btns(row).map((b) => [b.disabled, b.getAttribute("aria-disabled")]), [[false, "true"], [false, "true"]]);
  for (const b of t.btns(row)) b.click();
  assert.deepStrictEqual([t.menu(), t.box.opened, t.box.asked.length], [null, [], 1]);
  assert.strictEqual(t.ctl("review", t.row("b2")).getAttribute("aria-disabled"), null, "the others work");
  answer({ deleted: true });
  await settle();
  assert.strictEqual(t.ctl("more", t.row("feat")).getAttribute("aria-disabled"), null, "and off again after the answer");
});

test("Delete… on a same-changes row asks its own words and sends that tip", async () => {
  const t = await page(LIST([], { on_base: [OB("same-changes", "s")] }), { post: () => ({ deleted: true }) });
  await press(t, "Delete…");
  assert.ok(t.box.asked[0].body.startsWith("Its changes are already on main under other commits."));
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/discard-branch", { branch: "s", tip: "tip-s" }]]);
});

test("Bring it back: the entry's branch and tip, then the list; a stale entry is not a failure", async () => {
  const gone = LIST([], { deleted: [{ branch: "d", tip: "t9", at: "" }] });
  const t = await page(gone, { post: () => ({ started: true }) });
  t.box.calls.length = 0;
  await press(t, "Bring it back");
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/bring-back", { branch: "d", tip: "t9" }]]);
  assert.deepStrictEqual(said(t), [["Bringing work home…", ""]]);
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/p/branches", "/api/came-home"]);
  assert.strictEqual(t.box.asked.length, 0, "it loses nothing, so it asks nothing");
  const s = await page(gone, { post: refuse("stale", "no such entry") });
  await press(s, "Bring it back");
  assert.deepStrictEqual(said(s), [["The list changed; it is up to date now.", ""]]);
  assert.strictEqual(s.gets(), 2);
  const f = await page(gone, { post: refuse("busy", "a return is running") });
  await press(f, "Bring it back");
  assert.deepStrictEqual(said(f), [["Could not bring it back: a return is running", "error"]]);
});

// --- reload, poll, bring home -------------------------------------------------------------------

test("a project that is not a private copy makes no request", async () => {
  const t = chPage({ api: () => { throw new Error("no request expected"); } });
  await t.run("cameHomeReload('q')");
  assert.deepStrictEqual(t.box.calls, []);
});

test("a 409 says there is no private copy in the server's words; a later failure keeps the list and says it is from before", async () => {
  let fail = null;
  const t = await page(() => { if (fail) throw fail; return LIST(FEAT()); });
  fail = Object.assign(new Error("boom"), { status: 500 });
  await t.run("cameHomeReload('p')");
  assert.deepStrictEqual(t.names(), ["box/feat"], "kept");
  assert.deepStrictEqual(texts(t.cls("ch-err")), ["Could not read the branches again: boom"]);
  fail = Object.assign(new Error("This project has no private copy yet."), { status: 409 });
  await t.run("cameHomeReload('p')");
  assert.deepStrictEqual(t.names(), []);
  assert.deepStrictEqual(texts(t.cls("ch-msg")), ["This project has no private copy yet."]);
  assert.deepStrictEqual(t.box.toasts, []);
});

test("a first read that fails is said, with Try again", async () => {
  let fail = true;
  const t = await page(() => { if (fail) throw new Error("boom"); return LIST(FEAT()); });
  assert.deepStrictEqual(texts(t.cls("ch-msg")), ["Could not read the branches: boom", "Try again"]);
  fail = false;
  await press(t, "Try again");
  assert.deepStrictEqual(t.names(), ["box/feat"]);
});

test("an older reply landing after a newer one does not win", async () => {
  const waits = [];
  const t = await page(() => new Promise((r) => waits.push(r)));
  const second = t.run("cameHomeReload('p')");
  waits[1](LIST(FEAT({ branch: "new" })));
  await second;
  waits[0](LIST(FEAT({ branch: "old" })));
  await settle();
  assert.deepStrictEqual(t.names(), ["box/new"]);
});

test("while a return runs it reads again every 3 s, and when it ends the profile list and the count are read", async () => {
  let returning = true;
  const t = await page(() => LIST(FEAT(), { returning }));
  assert.deepStrictEqual(texts(t.cls("ch-status")), ["Bringing work home…"]);
  let next = t.timer();
  assert.strictEqual(next.ms, 3000);
  next.fn();
  await settle();
  assert.strictEqual(t.gets(), 2);
  returning = false;
  next = t.timer();
  t.box.calls.length = 0;
  next.fn();
  await settle();
  assert.strictEqual(t.timer(), null, "stopped");
  assert.strictEqual(t.box.quiet, 1, "the profile list is refreshed once");
  assert.deepStrictEqual(t.box.calls.sort(), ["/api/came-home", "/api/profiles/p/branches"]);
  assert.strictEqual(t.cls("ch-status").length, 0);
});

test("the read after a lost delete that hangs too: it has an end, and the re-read takes over", async () => {
  let hang = false, bound;
  const t = await page(LIST(FEAT()), { post: () => { hang = true; return lost(); } });
  const answer = t.box.answer;
  t.box.answer = (u, o) => {
    if (!hang || !u.endsWith("/branches")) return answer(u, o);
    bound = o && o.timeoutMs;
    if (!bound) return new Promise(() => {}); // for ever, as a dead connection
    throw Object.assign(new Error("The server did not answer within 30 s."), { timedOut: true });
  };
  await discard(t, "feat");
  assert.ok(bound > 10000 && bound <= 60000, "longer than the server's own 10 s: " + bound);
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["No answer from CuliBox. Checking whether it was deleted\u2026"]);
  hang = false;
  t.timer().fn();
  await settle();
  assert.deepStrictEqual(texts(t.cls("ch-meta", t.row("feat"))), ["2 commits", HERE]);
});

test("a list that came ends the asking: a later read that fails starts none", async () => {
  let down = false;
  const t = await page(() => { if (down) throw new TypeError("Failed to fetch"); return LIST(FEAT()); }, { post: lost });
  await discard(t, "feat");
  down = true;
  await t.run("cameHomeReload('p')");
  assert.strictEqual(t.timer(), null);
});

test("a return started after one that outlasted the 5 minutes, and a lost delete then, are followed", async () => {
  for (const press of [(t) => { t.el("camehome-bring").click(); }, (t) => discard(t, "feat")]) {
    let down = false;
    const t = await page(() => { if (down) throw new TypeError("Failed to fetch"); return LIST(FEAT(), { returning: true }); },
      { post: (u) => { if (u.endsWith("/bring-home")) return { started: true }; down = true; return lost(); } });
    t.run("cameHomeReads.get('p').since -= 6 * 60 * 1000");
    t.timer().fn();
    await settle();
    assert.strictEqual(t.timer(), null, "it gave up");
    await press(t);
    await settle();
    assert.ok(t.timer(), "and asks again");
  }
});

test("a return whose first look fails with the page closed: asked again, and what it changed is read when it is known to be over", async () => {
  let down = true;
  const t = await page(LIST(FEAT()));
  t.run("closePage()");
  t.box.answer = (u, o) => {
    if (o && o.method === "POST") return { started: true };
    if (u === "/api/came-home") return { repos: [] };
    if (down) throw new TypeError("Failed to fetch");
    return LIST(FEAT());
  };
  await t.run("cameHomeStarted('p')");
  await settle();
  const next = t.timer();
  assert.ok(next, "asked again");
  down = false;
  t.box.calls.length = 0;
  t.box.quiet = 0;
  next.fn();
  await settle();
  assert.deepStrictEqual([t.box.calls, t.box.quiet, t.timer()], [["/api/profiles/p/branches", "/api/came-home"], 1, null]);
});

test("the poll stops after 5 minutes", async () => {
  const t = await page(LIST(FEAT(), { returning: true }));
  t.run("cameHomeReads.get('p').since -= 4 * 60 * 1000");
  t.timer().fn();
  await settle();
  const next = t.timer();
  assert.ok(next, "4 minutes in: still asking");
  t.run("cameHomeReads.get('p').since -= 61 * 1000");
  next.fn();
  await settle();
  assert.strictEqual(t.timer(), null, "past 5 minutes: it gave up");
});

test("a page closed while a return runs: it is asked after until it ends, for the count in the sidebar and the not-home lines", async () => {
  let returning = true;
  const t = await page(() => LIST(FEAT(), { returning }));
  t.el("camehome-bring").click();
  await settle();
  t.run("closePage()");
  t.box.calls.length = 0;
  t.timer().fn();
  await settle();
  returning = false;
  t.timer().fn();
  await settle();
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/p/branches", "/api/profiles/p/branches", "/api/came-home"]);
  assert.deepStrictEqual([t.box.quiet, t.timer()], [1, null]);
});

test("on a phone nothing is asked after: it shows no count and has no page", async () => {
  const t = phone(() => ({ started: true }));
  t.box.answer = (u, o) => (o ? { started: true } : LIST(FEAT(), { returning: true }));
  await t.box.cameHomeBringHome("p", null);
  const n = t.box.calls.length;
  const next = t.timer();
  if (next) next.fn();
  await settle();
  assert.strictEqual(t.box.calls.length, n);
});

test("why the last Bring work home did not run is at the top, under the button that started it", async () => {
  const t = await page(LIST(FEAT(), { last: { at: "t", skipped: "deferred" }, cut: true, skipped: 1 }));
  assert.deepStrictEqual(texts(t.cls("ch-status")), ["Last Bring work home did not run: it ran out of time. Try again.", "Showing the 500 newest.", "1 box/* branch with a name CuliBox does not use is not listed."]);
  assert.strictEqual(t.body().children[0], t.cls("ch-status")[0]);
});

// The phone's editor calls cameHomeBringHome and cameHomeOverride too (app.js renderPfNotHome): the page is not open then.
const phone = (post) => chPage({ width: 390, api: (u, op) => (op && op.method === "POST" ? post(u, op) : LIST(FEAT())) });

test("cameHomeBringHome: POST, a toast, then the list again; a refusal is an error toast", async () => {
  const t = phone(() => ({ started: true }));
  const btn = t.doc.createElement("button");
  await t.box.cameHomeBringHome("p", btn);
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/bring-home", null]]);
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/p/branches"], "and on a phone no count, which it does not show");
  assert.deepStrictEqual(said(t), [["Bringing work home…", ""]]);
  assert.strictEqual(t.box.quiet, 1, "a return that was already over refreshes the profile list");
  const r = phone(() => { throw new Error("already bringing this profile's work home"); });
  await r.box.cameHomeBringHome("p", null);
  assert.deepStrictEqual(said(r), [["Bring work home failed: already bringing this profile's work home", "error"]]);
  assert.deepStrictEqual(r.box.calls, []);
});

test("cameHomeBringHome with an override posts that one branch and word as JSON (#426)", async () => {
  const t = phone(() => ({ started: true }));
  await t.box.cameHomeBringHome("p", null, { branch: "<i>x", override: "old-history" });
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/bring-home", { branch: "<i>x", override: "old-history" }]]);
});

test("cameHomeBringHome: a stale 409 says the list changed, reads the profile and the list again, and is not a failure (#426)", async () => {
  const t = phone(refuse("stale", "box/b is no longer not-ff"));
  await t.box.cameHomeBringHome("p", null, { branch: "b", override: "overwrite" });
  assert.deepStrictEqual(said(t), [["The list changed; it is up to date now.", ""]]);
  assert.strictEqual(t.box.quiet, 1);
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/p/branches"]);
  const b = phone(refuse("busy", "already bringing this profile's work home"));
  await b.box.cameHomeBringHome("p", null, { branch: "b", override: "overwrite" });
  assert.deepStrictEqual(said(b), [["Bring work home failed: already bringing this profile's work home", "error"]]);
  assert.strictEqual(b.box.quiet, 0);
});

test("cameHomeOverride: one confirm; only OK posts; a row with no override asks nothing (#426)", async () => {
  const t = phone(() => ({ started: true }));
  const over = (nh, btn) => t.box.cameHomeOverride("p", nh, btn || null);
  t.box.reply = "cancel";
  await over({ branch: "feat", reason: "not-ff" });
  assert.deepStrictEqual([t.box.asked[0].title, t.box.asked[0].danger, t.box.asked[0].focusCancel], ["Overwrite box/feat?", true, true]);
  assert.deepStrictEqual(t.box.posts, []);
  t.box.reply = "confirm";
  await over({ branch: "feat", reason: "not-ff" });
  await over({ branch: "r", reason: "refused", overridable: true, detail: "d" });
  assert.deepStrictEqual(t.box.posts.map((x) => x[1]), [{ branch: "feat", override: "overwrite" }, { branch: "r", override: "old-history" }]);
  t.box.asked.length = 0;
  await over({ branch: "q", reason: "refused" });
  await over({ branch: "o", reason: "off" });
  assert.strictEqual(t.box.asked.length, 0);
});

test("cameHomeOverride: the row's button is off while its confirm is open and back after Cancel; a second press meanwhile asks nothing (#426)", async () => {
  const t = phone(() => ({}));
  let release;
  t.box.reply = () => new Promise((r) => { release = r; });
  const btn = { disabled: false };
  const p1 = t.box.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, btn);
  assert.strictEqual(btn.disabled, true, "off while the confirm is open");
  await t.box.cameHomeOverride("p", { branch: "feat", reason: "not-ff" }, btn);
  assert.strictEqual(t.box.asked.length, 1, "no second confirm");
  release("cancel");
  await p1;
  assert.strictEqual(btn.disabled, false, "back after Cancel");
});

test("a copy that fails says what to do, as an error", async () => {
  const t = await page(LIST(FEAT()), { box: { copyText: (_, done) => done(false) } });
  t.openMenu("feat");
  t.item("Copy review command").click();
  assert.deepStrictEqual(said(t), [["Could not copy. Select the command and copy it.", "error"]]);
});

test("camehome.js has no innerHTML and index.html loads it before the pages that use it", () => {
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML/.test(SRC.replace(/\/\/.*$/gm, "")), "no markup from a string");
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("camehome.js") > 0);
  assert.ok(at("camehome.js") < at("keptview.js") && at("keptview.js") < at("camehomepage.js") && at("camehomepage.js") < at("profilepage.js"));
});
