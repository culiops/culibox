"use strict";
// camehomepage.js: the Came home page (desktop): which repo it shows, its order, search, folds and row menu, what survives a repaint,
// two private copies of one repo, the links that lead to it, and the count in the sidebar and on the project page. The rows' own words
// and the calls are camehome.test.js's.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { chPage, settle } = require("./chpage.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
// Nodes are compared by identity: a failing strictEqual would print the whole page, which takes minutes.
const same = (a, b, msg) => assert.ok(a === b, msg || "another node");
const texts = (nodes) => Array.from(nodes).map((n) => n.textContent);
const plain = (v) => JSON.parse(JSON.stringify(v));

const B = (n, more) => Object.assign({ branch: "b" + n, tip: "t" + n, details: true, host_files: { rows: [], count: 0 }, ahead: 1, review: "rv" + n, flagged: 0, record: "" }, more);
const many = (n, more) => Array.from({ length: n }, (_, i) => B(i + 1, more));
const ANS = (branches, more) => Object.assign({ repo: "/r", base: "main", branches, on_base: [], deleted: [] }, more);
const REPO = (profiles, waiting, more) => Object.assign({ repo: "/r", profiles, base: "main", waiting, cut: false, newest: 1, error: "" }, more);
const NOTHOME = (branches, more) => Object.assign({ at: "2026-12-23T10:00:00Z", base: "main", branches }, more);

// make({branches: {name: answer | fn}, repos, kept, post, profiles, width})
function make(o) {
  const t = chPage({
    profiles: o.profiles, width: o.width,
    api: (u, op) => {
      if (op && op.method === "POST") return o.post ? o.post(u, op) : {};
      if (u === "/api/came-home") return { repos: typeof o.repos === "function" ? o.repos() : o.repos || [] };
      const m = /^\/api\/profiles\/([^/]+)\/(branches|kept)$/.exec(u);
      if (m[2] === "kept") return { stores: (o.kept || {})[m[1]] || [] };
      const a = (o.branches || {})[m[1]];
      return typeof a === "function" ? a() : a || ANS([]);
    },
  });
  t.reads = (what) => t.box.calls.filter((u) => u.endsWith(what)).length;
  t.reload = async (name) => { await t.run("cameHomeReload(" + JSON.stringify(name || "p") + ")"); await settle(); };
  t.sections = () => Array.from(t.body().children).filter((n) => !n.hidden && n.textContent !== "").map((n) => n.dataset.chId);
  t.fold = (label) => t.cls("ch-fold").find((b) => b.textContent.includes(label));
  return t;
}
const KEPT = [{ key: "k", kept: [{ path: ".cache/x", bytes: 10, files: 1, kept_at: "2026-12-01T00:00:00Z", status: "kept" }] }];

// --- the page --------------------------------------------------------------------------------------------------

test("the page's head: one h1, the line with the project, a labelled search, and Esc", async () => {
  const t = make({ branches: { p: ANS(many(1), { base: "dev" }) } });
  assert.strictEqual(await t.open("p"), true);
  assert.strictEqual(t.run("currentPage()"), "camehome-page");
  assert.strictEqual(t.dlg.getAttribute("aria-labelledby"), "camehome-title");
  assert.strictEqual(t.el("camehome-title").tag, "h1");
  assert.strictEqual(t.el("camehome-desc").textContent, "Work from your boxes that is not on dev yet. Project: p");
  assert.strictEqual(t.el("camehome-q").getAttribute("aria-label"), "Find a branch");
  assert.strictEqual(t.el("camehome-bring").hidden, false);
  assert.strictEqual(t.el("camehome-repo").hidden, true, "one repo: nothing to pick");
  assert.ok(t.dlg.querySelector('[data-close="camehome-page"]'));
  assert.strictEqual(t.doc.activeElement, t.el("camehome-title"));
});

test("the order: not home, the five newest, Older, already on the base, deleted, kept from boxes, the lines under it", async () => {
  const t = make({
    profiles: [{ name: "p", clone_of: "/r", not_home: NOTHOME([{ branch: "x", reason: "off" }]) }],
    branches: { p: ANS(many(7), { on_base: [{ branch: "m", tip: "tm", how: "merged" }], deleted: [{ branch: "d", tip: "td", at: "" }], cut: true, returning: true }) },
    kept: { p: KEPT },
  });
  await t.open("p");
  assert.deepStrictEqual(t.sections(), ["run p", "nothome p", "list", "older", "base", "gone", "kept p", "status 0"]);
  assert.deepStrictEqual(t.names(), ["box/b1", "box/b2", "box/b3", "box/b4", "box/b5", "box/d"], "in the server's order, five of them");
});

test("Older: a real button with the arrow before the title and a count; it opens and closes in place", async () => {
  const t = make({ branches: { p: ANS(many(47)) } });
  await t.open("p");
  const f = t.fold("Older");
  assert.strictEqual(f.tag, "button");
  assert.deepStrictEqual([f.getAttribute("aria-expanded"), f.children[0].getAttribute("data-icon"), f.children[1].textContent, f.children[2].textContent], ["false", "chevron-right", "Older", "42 branches"]);
  f.focus();
  f.click();
  assert.strictEqual(t.names().length, 47);
  const open = t.fold("Older");
  assert.deepStrictEqual([open.getAttribute("aria-expanded"), open.children[0].getAttribute("data-icon")], ["true", "chevron-down"]);
  assert.strictEqual(t.doc.activeElement, open, "the keyboard stays on it");
  open.click();
  assert.strictEqual(t.names().length, 5);
  const five = make({ branches: { p: ANS(many(5)) } });
  await five.open("p");
  assert.strictEqual(five.fold("Older"), undefined, "nothing older, no fold");
});

test("deleted branches: a short list is open, a long one is folded, and either stays as a person set it", async () => {
  const gone = (n) => ANS([], { deleted: Array.from({ length: n }, (_, i) => ({ branch: "d" + i, tip: "t" + i, at: "" })) });
  const t = make({ branches: { p: () => t.ans } });
  t.ans = gone(1);
  await t.open("p");
  assert.ok(t.fold("1 deleted branch is not brought back"));
  assert.ok(t.btn("Bring it back"));
  t.fold("1 deleted").click();
  assert.strictEqual(t.btn("Bring it back"), undefined);
  t.ans = gone(2);
  await t.reload();
  assert.strictEqual(t.fold("2 deleted branches are not brought back").getAttribute("aria-expanded"), "false", "closed by hand: it stays closed");
  const l = make({ branches: { p: gone(6) } });
  await l.open("p");
  assert.strictEqual(l.fold("6 deleted").getAttribute("aria-expanded"), "false");
  const e = make({ branches: { p: ANS(many(1), { deleted_error: "The deleted list cannot be read." }) } });
  await e.open("p");
  assert.deepStrictEqual(texts(e.cls("ch-err")), ["The deleted list cannot be read."]);
});

test("a repo that could not be read shows the server's sentence, and no fold or card around nothing", async () => {
  const t = make({ branches: { p: ANS([], { base: "", error: "<b>no base</b>" }) } });
  await t.open("p");
  assert.deepStrictEqual(texts(t.cls("ch-err")), ["<b>no base</b>"]);
  assert.strictEqual(t.body().querySelectorAll("b").length, 0);
  assert.deepStrictEqual(t.sections(), ["list"]);
  t.type("x");
  assert.deepStrictEqual(texts(t.cls("ch-msg")), ["<b>no base</b>"], "a search does not say 'No branch matches' of a list that was never read");
});

test("both folds on one page: the focus stays on the one that was pressed", async () => {
  const t = make({ branches: { p: ANS(many(8), { deleted: Array.from({ length: 7 }, (_, i) => ({ branch: "d" + i, tip: "t" + i, at: "" })) }) } });
  await t.open("p");
  for (const label of ["7 deleted", "Older", "7 deleted", "Older"]) {
    t.fold(label).focus();
    t.fold(label).click();
    same(t.doc.activeElement, t.fold(label), label);
  }
});

test("Older says when its newest branch last changed, with the year when it is not this one, and nothing for a date it does not know", async () => {
  const year = new Date().getFullYear();
  const say = async (when) => {
    const t = make({ branches: { p: ANS([...many(5), B(6, { when }), B(7, { when: 1 })]) } });
    await t.open("p");
    return t.cls("ch-meta", t.fold("Older"))[0].textContent;
  };
  const sec = (y, m, d) => new Date(y, m, d, 12).getTime() / 1000;
  const day = (y, m, d, o) => new Date(y, m, d, 12).toLocaleDateString(undefined, Object.assign({ month: "short", day: "numeric" }, o));
  assert.strictEqual(await say(sec(year, 0, 1)), "2 branches, last change " + (new Date() < new Date(year, 0, 1, 12) ? day(year, new Date().getMonth(), new Date().getDate()) : day(year, 0, 1)));
  assert.strictEqual(await say(sec(year - 1, 11, 9)), "2 branches, last change " + day(year - 1, 11, 9, { year: "numeric" }));
  for (const bad of [undefined, 0, -4, "x", 1e20]) assert.strictEqual(await say(bad), "2 branches", String(bad));
  const now = new Date();
  assert.strictEqual(await say(sec(year + 3, 5, 1)), "2 branches, last change " + day(now.getFullYear(), now.getMonth(), now.getDate()), "a date ahead of the clock is today, as on the row");
});

test("every branch left out for its name: the line that says so, and no empty card", async () => {
  const t = make({ branches: { p: ANS([], { skipped: 2 }) } });
  await t.open("p");
  assert.strictEqual(t.cls("ch-card").length, 0);
  assert.deepStrictEqual(texts(t.cls("ch-status")), ["2 box/* branches with names CuliBox does not use are not listed."]);
});

test("a list that could not be read again has its own Try again", async () => {
  let fail = false;
  const t = make({ branches: { p: () => { if (fail) throw new Error("boom"); return ANS(many(1)); } } });
  await t.open("p");
  fail = true;
  await t.reload();
  assert.deepStrictEqual(texts(t.cls("ch-err")), ["Could not read the branches again: boom"]);
  fail = false;
  t.btn("Try again").click();
  await settle();
  assert.deepStrictEqual([t.cls("ch-err").length, t.btn("Try again")], [0, undefined]);
});

// --- search ----------------------------------------------------------------------------------------------------

test("search looks through every branch the page knows, opens no fold, and says when none matches", async () => {
  const t = make({
    profiles: [{ name: "p", clone_of: "/r", not_home: NOTHOME([{ branch: "x", reason: "off" }]) }],
    branches: { p: ANS([...many(7), B(8, { branch: "Fix/Seven" })], {
      on_base: [{ branch: "fix-merged", tip: "1", how: "merged" }, { branch: "fix-same", tip: "2", how: "same-changes" }], deleted: [{ branch: "fix-gone", tip: "3", at: "" }],
    }) },
    kept: { p: KEPT },
  });
  await t.open("p");
  t.type("fix");
  assert.deepStrictEqual(t.names(), ["box/Fix/Seven", "box/fix-same", "box/fix-merged", "box/fix-gone"]);
  assert.deepStrictEqual(t.sections(), ["list"], "the other cards step aside");
  assert.ok(t.ctl("review", t.row("Fix/Seven")) && t.btn("Delete…", t.row("fix-same")) && t.btn("Bring it back", t.row("fix-gone")), "a match can be acted on");
  assert.strictEqual(t.btns(t.row("fix-merged")).length, 0);
  t.type("  BOX/b7 ");
  assert.deepStrictEqual(t.names(), ["box/b7"], "any case, and the name as the page writes it");
  t.type("zzz");
  assert.deepStrictEqual(texts(t.cls("ch-msg")), ["No branch matches."]);
  t.type("");
  assert.strictEqual(t.fold("Older").getAttribute("aria-expanded"), "false");
  assert.deepStrictEqual(t.sections(), ["nothome p", "list", "older", "base", "gone", "kept p"]);
});

test("Esc clears a search and leaves the page open; with nothing typed the key is the page's", async () => {
  const t = make({ branches: { p: ANS(many(2)) } });
  await t.open("p");
  const q = t.el("camehome-q");
  t.type("b2");
  assert.strictEqual(t.key(q, "Escape").defaultPrevented, true);
  assert.deepStrictEqual([q.value, t.names().length], ["", 2]);
  assert.strictEqual(t.key(q, "Escape").defaultPrevented, false);
});

// --- the row's menu --------------------------------------------------------------------------------------------

test("the ⋯ menu in each state of a branch", async () => {
  const t = make({ branches: { p: ANS([
    B(1), B(2, { record: "r2" }), B(3, { record: "r3", flagged: 1 }), B(4, { flagged: 2 }), B(5, { checked_out: true, flagged: 1, record: "r5" }), B(6, { tip: "" }),
  ]) } });
  await t.open("p");
  t.fold("Older").click();
  const menu = (b) => t.openMenu(b).map((i) => [i.textContent, i.className.includes("is-danger"), i.getAttribute("aria-disabled")]);
  const copy = ["Copy review command", false, null];
  assert.deepStrictEqual(menu("b1"), [copy, ["Delete branch…", true, null]]);
  assert.deepStrictEqual(menu("b2"), [["Review flags", false, null], copy, ["Delete branch…", true, null]]);
  assert.deepStrictEqual(menu("b3"), [["Review flags", false, null], copy, ["Review flags first", false, null]]);
  t.item("Review flags first").click();
  menu("b4");
  t.item("Review flags first").click();
  assert.deepStrictEqual(t.box.opened, ["r3", { cloneOf: "/r" }], "the record, or every flagged file of the repo without one");
  assert.deepStrictEqual(menu("b5")[2], ["Delete branch… (checked out in your repo)", true, "true"], "off, and it says why");
  t.items()[2].click();
  assert.ok(t.menu(), "a press on it does nothing");
  assert.deepStrictEqual(menu("b6"), [copy], "no tip to send, no delete");
  assert.deepStrictEqual(t.box.posts, []);
});

test("the menu's keyboard: focus goes in, the arrows step over what is off, Esc gives it back and does not close the page", async () => {
  const t = make({ branches: { p: ANS([B(1, { record: "r", checked_out: true })]) } });
  await t.open("p");
  const more = t.ctl("more", t.row("b1"));
  t.openMenu("b1");
  assert.strictEqual(t.menu().getAttribute("role"), "menu");
  assert.strictEqual(t.menu().getAttribute("aria-label"), "More actions for box/b1");
  assert.strictEqual(more.getAttribute("aria-expanded"), "true");
  assert.strictEqual(t.doc.activeElement, t.item("Review flags"));
  t.key(t.menu(), "ArrowDown");
  assert.strictEqual(t.doc.activeElement, t.item("Copy review command"));
  t.key(t.menu(), "ArrowDown");
  assert.strictEqual(t.doc.activeElement, t.item("Review flags"), "over the one that is off, and around");
  const esc = t.key(t.menu(), "Escape");
  assert.ok(esc.defaultPrevented && esc.propagationStopped);
  assert.deepStrictEqual([t.menu(), t.doc.activeElement === more, more.getAttribute("aria-expanded")], [null, true, "false"]);
  assert.strictEqual(t.run("currentPage()"), "camehome-page");
  t.openMenu("b1");
  t.key(t.menu(), "Tab");
  assert.strictEqual(t.menu(), null);
});

test("a branch that is checked out says so on its row, where no key press or pointer is needed to read it", async () => {
  const t = make({ branches: { p: ANS([B(1, { checked_out: true }), B(2)]) } });
  await t.open("p");
  assert.deepStrictEqual([1, 2].map((n) => t.cls("ch-meta", t.row("b" + n))[0].textContent), ["1 commit · checked out in your repo", "1 commit"]);
});

test("the window crossing to a phone's width closes the menu", async () => {
  const t = make({ branches: { p: ANS(many(1)) } });
  t.run("chStart()");
  await t.open("p");
  t.openMenu("b1");
  t.box.innerWidth = 600;
  assert.ok(t.box.media.length > 0);
  t.box.media.forEach((fn) => fn());
  same(t.menu(), null, "the menu is still there");
});

test("one menu at a time; a second press, a click elsewhere, a resize and closing the page close it", async () => {
  const t = make({ branches: { p: ANS(many(2)) } });
  await t.open("p");
  t.openMenu("b1");
  t.openMenu("b2");
  assert.strictEqual(t.doc.body.querySelectorAll(".ch-menu").length, 1);
  assert.strictEqual(t.ctl("more", t.row("b1")).getAttribute("aria-expanded"), "false");
  t.openMenu("b2");
  assert.strictEqual(t.menu(), null, "the same ⋯ again");
  t.openMenu("b1");
  t.el("camehome-title").click();
  assert.strictEqual(t.menu(), null);
  t.openMenu("b1");
  t.box.ev.resize.forEach((fn) => fn());
  assert.strictEqual(t.menu(), null);
  t.openMenu("b1");
  t.run("closePage()");
  assert.strictEqual(t.menu(), null);
});

// --- nothing is built again under the user ---------------------------------------------------------------------

test("a read that brings the same thing leaves every node, the open menu, the search, the fold and the focus alone", async () => {
  const t = make({ branches: { p: () => ANS(many(7), { returning: true, on_base: [{ branch: "m", tip: "1", how: "merged" }], deleted: [{ branch: "d", tip: "2", at: "" }] }) }, kept: { p: KEPT } });
  await t.open("p");
  t.fold("Older").click();
  const nodes = t.btns();
  t.openMenu("b7");
  const item = t.doc.activeElement;
  await t.reload();
  await t.run("keptReload('p')");
  assert.deepStrictEqual(t.btns().map((b, i) => b === nodes[i]), nodes.map(() => true));
  assert.ok(t.menu() && t.doc.activeElement === item, "the menu is open, on the same item");
});

test("a new branch at the top leaves the other rows' nodes, the menu and its focus", async () => {
  let list = many(3);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  const row = t.row("b2");
  t.openMenu("b2");
  list = [B(9), ...list];
  await t.reload();
  assert.deepStrictEqual(t.names(), ["box/b9", "box/b1", "box/b2", "box/b3"]);
  assert.strictEqual(t.row("b2"), row);
  assert.ok(t.menu().contains(t.doc.activeElement));
});

test("a branch that moved while its menu is open: the menu stays, on the new row's button, and deletes the new tip", async () => {
  let list = many(2);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.openMenu("b1");
  t.key(t.menu(), "ArrowDown");
  list = [B(1, { tip: "NEW", ahead: 4 }), B(2)];
  await t.reload();
  assert.strictEqual(t.doc.activeElement, t.item("Delete branch…"), "the same item has the focus");
  assert.strictEqual(t.ctl("more", t.row("b1")).getAttribute("aria-expanded"), "true");
  t.item("Delete branch…").click();
  await settle();
  assert.ok(t.box.asked[0].body.startsWith("It has 4 commits"), "the question is about what the page shows now");
  assert.deepStrictEqual(t.box.posts[0][1], { branch: "b1", tip: "NEW" });
});

test("files flagged while the menu is open turn Delete into the review", async () => {
  let list = many(1);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.openMenu("b1");
  list = [B(1, { flagged: 1, record: "r1" })];
  await t.reload();
  assert.deepStrictEqual(texts(t.items()), ["Review flags", "Copy review command", "Review flags first"]);
});

test("the menu goes with its branch, and the focus to the row that took its place", async () => {
  let list = many(3);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.ctl("more", t.row("b2")).focus();
  t.openMenu("b2");
  list = [B(1), B(3)];
  await t.reload();
  assert.strictEqual(t.menu(), null);
  assert.ok(t.row("b3").contains(t.doc.activeElement));
});

test("focus on a row's button survives its row being drawn again; after the last row is gone it is on the title", async () => {
  let list = [B(1)];
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.ctl("more", t.row("b1")).focus();
  list = [B(1, { ahead: 9 })];
  await t.reload();
  assert.strictEqual(t.doc.activeElement, t.ctl("more", t.row("b1")));
  list = [];
  await t.reload();
  assert.strictEqual(t.doc.activeElement, t.el("camehome-title"));
});

test("a repaint takes no focus from somewhere else", async () => {
  let list = many(2);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.ctl("review", t.row("b1")).focus();
  t.el("camehome-q").focus();
  t.type("b");
  list = [B(2)];
  await t.reload();
  assert.strictEqual(t.doc.activeElement, t.el("camehome-q"));
  assert.strictEqual(t.el("camehome-q").value, "b");
  assert.deepStrictEqual(t.names(), ["box/b2"], "and the search still applies");
});

test("an open folder in Kept from boxes survives a search and a read that brings the same", async () => {
  const t = make({ branches: { p: ANS(many(1)) }, kept: { p: KEPT } });
  await t.open("p");
  t.btn("View").click();
  assert.strictEqual(t.cls("pfv-kept-tree").length, 1);
  t.type("b");
  assert.strictEqual(t.cls("pfv-kept")[0].hidden, true);
  t.type("");
  await t.run("keptReload('p')");
  assert.strictEqual(t.cls("pfv-kept")[0].hidden, false);
  assert.strictEqual(t.cls("pfv-kept-tree").length, 1);
});

test("a Not home card that changes under the focus keeps it on its title, never on an Overwrite", async () => {
  const t = make({ profiles: [{ name: "p", clone_of: "/r", not_home: NOTHOME([{ branch: "c", reason: "not-ff" }]) }], branches: { p: ANS([]) } });
  await t.open("p", { at: "nothome" });
  const title = () => t.cls("ch-h", t.cls("ch-nh")[0])[0];
  same(t.doc.activeElement, title());
  const read = (branches) => { t.box.profiles = [{ name: "p", clone_of: "/r", not_home: NOTHOME(branches) }]; t.run("chProfiles()"); };
  read([{ branch: "a", reason: "not-ff" }, { branch: "c", reason: "not-ff" }]);
  same(t.doc.activeElement, title());
  // On a branch's own button it stays with that branch, and goes to the title when the branch is gone.
  t.btn("Overwrite box/c…").focus();
  read([{ branch: "b", reason: "not-ff" }, { branch: "a", reason: "not-ff" }, { branch: "c", reason: "not-ff" }]);
  same(t.doc.activeElement, t.btn("Overwrite box/c…"));
  read([{ branch: "b", reason: "not-ff" }, { branch: "a", reason: "not-ff" }]);
  same(t.doc.activeElement, title());
});

test("focus that left the page is not pulled back into the list; focus in the question or the menu is not a leaving", async () => {
  let list = many(3);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  const side = t.doc.createElement("button");
  t.doc.body.append(side);
  const change = async () => { list = list.map((b) => Object.assign({}, b, { ahead: b.ahead + 1 })); await t.reload(); };
  const at = () => t.row("b1").contains(t.doc.activeElement);
  t.ctl("more", t.row("b1")).focus();
  side.focus();
  side.blurAway();
  await change();
  same(t.doc.activeElement, t.doc.body, "the sidebar, then empty space");
  // The menu, then empty space.
  t.openMenu("b1");
  t.doc.activeElement.blurAway();
  t.dlg.click();
  await change();
  same(t.doc.activeElement, t.doc.body, "the menu, then empty space");
  // The question took the focus and its opener was drawn again meanwhile.
  t.ctl("more", t.row("b1")).focus();
  const cancel = t.doc.createElement("button");
  t.el("ask-modal").append(cancel);
  cancel.focus();
  await change();
  cancel.blurAway();
  await change();
  assert.ok(at(), "the question closed: back on the row");
});

// --- not home --------------------------------------------------------------------------------------------------

const NH = [{ branch: "a", reason: "off" }, { branch: "c", reason: "not-ff" }, { branch: "r", reason: "refused", overridable: true, detail: "clone fetch: refusing r: no" }, { branch: "k", reason: "checked-out" }];

test("Not home: the count, a line per branch with why and what to do, and each branch's own button (moved from the project page)", async () => {
  const t = make({ profiles: [{ name: "p", clone_of: "/r", not_home: NOTHOME(NH, { uncommitted: 3 }) }], branches: { p: ANS([]) } });
  await t.open("p");
  const card = t.cls("ch-nh")[0];
  assert.strictEqual(t.cls("ch-h", card)[0].textContent, "Not home");
  assert.strictEqual(t.cls("ch-meta", card)[0].textContent, "4 branches not home · 3 files not committed");
  assert.strictEqual(t.cls("ch-meta", card)[0].getAttribute("title").split("\n").length, 4);
  const rows = t.cls("ch-nh-row", card);
  assert.deepStrictEqual(rows.map((r) => [t.cls("ch-nh-why", r)[0].textContent, texts(t.cls("ch-meta", r)), texts(t.btns(r))]), [
    ["box/a was not brought home: auto-return is off for this project", [], []],
    ["box/c on the host has commits this branch lacks", [], ["Overwrite box/c…"]],
    ["the host refused the history of box/r", ["Rebase it in the box onto origin/main, or bring it home anyway after checking it.", "refusing r: no"], ["Bring home anyway…"]],
    ["box/k is checked out in your repo, so it did not move", ["Switch your repo to another branch, then Bring work home now."], []]]);
  assert.strictEqual(t.btn("Bring work home now", card), undefined, "one copy: the button is in the page's head");
  assert.ok(!/flag|warn|err/.test(card.className), "amber is for flagged files only");
  assert.ok(!/clone fetch|allow-old-history/.test(card.textContent), "no typed command");
});

test("Not home: Overwrite asks first with Cancel focused, then sends that one branch and word", async () => {
  const t = make({ profiles: [{ name: "p", clone_of: "/r", not_home: NOTHOME([{ branch: "<i>x", reason: "not-ff" }]) }], branches: { p: ANS([]) } });
  await t.open("p");
  assert.strictEqual(t.body().querySelectorAll("i").length, 0);
  t.box.reply = "cancel";
  t.btn("Overwrite box/<i>x…").click();
  await settle();
  assert.deepStrictEqual(t.box.posts, []);
  t.box.reply = "confirm";
  t.btn("Overwrite box/<i>x…").click();
  await settle();
  assert.deepStrictEqual([t.box.asked[1].danger, t.box.asked[1].focusCancel], [true, true]);
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/bring-home", { branch: "<i>x", override: "overwrite" }]]);
});

test("Not home: files not committed, and a copy that could not be checked, with no branch to name", async () => {
  const card = async (nh) => {
    const t = make({ profiles: [{ name: "p", clone_of: "/r", not_home: nh }], branches: { p: ANS([]) } });
    await t.open("p");
    const c = t.cls("ch-nh")[0];
    return c && [t.cls("ch-meta", c)[0].textContent, texts(t.cls("ch-nh-why", c))];
  };
  assert.deepStrictEqual(await card(NOTHOME([], { uncommitted: 2 })), ["2 files not committed", []]);
  assert.deepStrictEqual(await card(NOTHOME([], { error: "could not open the clone" })), ["work not checked", ["work not checked: could not open the clone"]]);
  assert.strictEqual(await card(NOTHOME([])), undefined);
  assert.strictEqual(await card(undefined), undefined);
});

test("Bring work home now in the head: the plain return, then the list and the count", async () => {
  const t = make({ branches: { p: ANS(many(1)) } });
  await t.open("p");
  t.box.calls.length = 0;
  t.el("camehome-bring").click();
  await settle();
  assert.deepStrictEqual(t.box.posts, [["/api/profiles/p/bring-home", null]]);
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/p/branches", "/api/came-home"]);
  assert.strictEqual(t.box.toasts[0][0], "Bringing work home…");
});

test("a profile list read again repaints Not home; a project that is gone leaves the page to another", async () => {
  const t = make({ profiles: [{ name: "p", clone_of: "/r" }, { name: "z", clone_of: "/z" }], branches: { p: ANS(many(1)), z: ANS([B(9)], { repo: "/z" }) } });
  await t.open("p");
  t.box.profiles = [{ name: "p", clone_of: "/r", not_home: NOTHOME(NH) }, { name: "z", clone_of: "/z" }];
  t.run("chProfiles()");
  assert.strictEqual(t.cls("ch-nh").length, 1);
  t.box.profiles = [{ name: "z", clone_of: "/z" }];
  t.run("chProfiles()");
  await settle();
  assert.deepStrictEqual(t.names(), ["box/b9"]);
});

// --- two private copies of one repo ----------------------------------------------------------------------------

const TWO = () => [{ name: "a", clone_of: "/r", not_home: NOTHOME([{ branch: "x", reason: "off" }]) }, { name: "b", clone_of: "/r", not_home: NOTHOME([{ branch: "y", reason: "not-ff" }]) }, { name: "z", clone_of: "/z" }];

test("two copies: the branches once, a Not home card and a Kept from boxes per project with its name, and one entry in the picker", async () => {
  const t = make({
    profiles: TWO(), repos: [REPO(["a", "b"], 2), REPO(["z"], 3, { repo: "/z" })],
    branches: { a: ANS(many(2)), b: ANS(many(2)), z: ANS([B(9)], { repo: "/z" }) }, kept: { a: KEPT, b: KEPT },
  });
  await t.run("chCountRead()");
  await t.open("b");
  assert.deepStrictEqual(t.sections(), ["nothome a", "nothome b", "list", "kept a", "kept b"]);
  assert.deepStrictEqual(t.names(), ["box/b1", "box/b2"]);
  assert.strictEqual(t.el("camehome-desc").textContent, "Work from your boxes that is not on main yet. Projects: a and b");
  assert.deepStrictEqual(texts(t.cls("ch-h", t.cls("ch-nh")[0])), ["Not home: a"]);
  assert.deepStrictEqual(texts(t.cls("pfv-sheet-h")), ["Kept from boxes: a", "Kept from boxes: b"]);
  assert.strictEqual(t.el("camehome-bring").hidden, true, "which copy? Each card has its own");
  const pick = t.el("camehome-repo");
  assert.strictEqual(pick.hidden, false);
  assert.deepStrictEqual(texts(pick.children), ["a, b (2)", "z (3)"]);
  const [ca, cb] = t.cls("ch-nh");
  assert.strictEqual(t.btn("Bring work home now", cb), undefined, "nothing in b a plain return can bring");
  t.btn("Bring work home now", ca).click();
  t.btn("Overwrite box/y…", cb).click();
  await settle();
  assert.deepStrictEqual(t.box.posts.map((x) => x[0]), ["/api/profiles/a/bring-home", "/api/profiles/b/bring-home"]);
});

test("two copies that say the same: every read keeps every row, and a press outstanding on one", async () => {
  const list = () => ANS([...many(7)], { on_base: [{ branch: "m", tip: "1", how: "merged" }, { branch: "s", tip: "2", how: "same-changes" }], deleted: [{ branch: "d", tip: "3", at: "" }] });
  const t = make({ profiles: TWO(), branches: { a: list, b: list }, post: () => new Promise(() => {}) });
  await t.open("a");
  const nodes = t.btns();
  t.btn("Bring it back").click();
  t.openMenu("b2");
  const item = t.doc.activeElement;
  for (const n of ["a", "b", "a"]) {
    await t.reload(n);
    assert.deepStrictEqual(t.btns().map((b, i) => b === nodes[i]), nodes.map(() => true), n);
    same(t.doc.activeElement, item);
  }
  assert.strictEqual(t.btn("Bring it back").disabled, true);
});

test("two copies: a delete with no answer, and the other copy's list has the branch at another commit: no Try again", async () => {
  const at = (tip) => ANS([B(1, { tip })]);
  let a = at("t1");
  const t = make({ profiles: TWO(), branches: { a: () => a, b: at("t1") }, post: () => { throw new TypeError("Failed to fetch"); } });
  await t.open("a");
  t.openMenu("b1");
  t.item("Delete branch…").click();
  await settle();
  assert.ok(t.btn("Try again"));
  assert.ok(t.box.posts[0][0].includes("/b/"), "it went to b, whose list was read last");
  a = at("t2");
  await t.reload("a");
  assert.strictEqual(t.btn("Try again"), undefined);
});

test("two copies: Try again sent for the other copy still knows the first delete had no answer, and its answer ends that", async () => {
  for (const [code, status, text] of [["moved", 409, "The branch changed, or the delete before this one worked."], ["", 500, "Delete failed: no"]]) {
    let post = () => { throw new TypeError("Failed to fetch"); };
    const t = make({ profiles: TWO(), branches: { a: ANS(many(1)), b: ANS(many(1)) }, post: () => post() });
    await t.open("a");
    t.openMenu("b1");
    t.item("Delete branch…").click();
    await settle();
    await t.reload("a");
    post = () => { throw Object.assign(new Error("no"), { status, code, body: { error: "no", code } }); };
    t.btn("Try again").click();
    await settle();
    assert.deepStrictEqual(t.box.posts.map((p) => /profiles\/(.)\//.exec(p[0])[1]), ["b", "a"]);
    assert.strictEqual(t.box.toasts[1][0], text);
    assert.deepStrictEqual([texts(t.cls("ch-meta", t.row("b1"))), t.btn("Try again")], [["1 commit"], undefined]);
  }
});

test("the page closed while the first count is read: nothing opens or is read when it comes", async () => {
  let count;
  const t = make({ branches: { p: ANS(many(1)) } });
  const answer = t.box.answer;
  t.box.answer = (u, o) => (u === "/api/came-home" ? new Promise((r) => { count = r; }) : answer(u, o));
  const opened = t.run("openCameHome()");
  await settle();
  t.run("closePage()");
  count({ repos: [REPO(["p"], 1)] });
  assert.strictEqual(await opened, false);
  await settle();
  assert.deepStrictEqual([t.run("chOpen()"), t.reads("/branches")], [false, 0]);
});

test("two copies: what is pressed goes to the copy whose list is on screen", async () => {
  const t = make({ profiles: TWO(), branches: { a: ANS(many(1)), b: ANS(many(1)) } });
  await t.open("a");
  await t.reload("a");
  t.ctl("review", t.row("b1")).click();
  await t.reload("b");
  t.ctl("review", t.row("b1")).click();
  assert.deepStrictEqual(t.box.opened.map((o) => o.profile), ["a", "b"]);
});

test("two copies: a return of the one that is not on top is shown and polled by its own name", async () => {
  let ret = true;
  const t = make({ profiles: TWO().map((p) => ({ name: p.name, clone_of: p.clone_of })), branches: { a: ANS(many(1)), b: () => ANS(many(1), { returning: ret }) } });
  await t.open("a");
  assert.deepStrictEqual(texts(t.cls("ch-status")), ["b: Bringing work home…"]);
  t.box.calls.length = 0;
  ret = false;
  t.timer().fn();
  await settle();
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/b/branches", "/api/came-home"]);
  assert.strictEqual(t.cls("ch-status").length, 0);
});

test("two copies: after a delete from one, the other's older list does not bring the branch back on screen", async () => {
  let list = many(2);
  const t = make({ profiles: TWO(), branches: { a: () => ANS(list), b: () => ANS(list) }, post: () => { list = [B(2)]; return { deleted: true }; } });
  await t.open("a");
  t.openMenu("b1");
  t.item("Delete branch…").click();
  await settle();
  assert.strictEqual(t.box.posts.length, 1);
  assert.deepStrictEqual(t.names(), ["box/b2"]);
});

test("two copies: Bring it back reads both, for the return may run in either", async () => {
  const t = make({ profiles: TWO(), branches: { a: ANS([], { deleted: [{ branch: "d", tip: "1", at: "" }] }), b: ANS([], { deleted: [{ branch: "d", tip: "1", at: "" }] }) } });
  await t.open("a");
  t.box.calls.length = 0;
  t.btn("Bring it back").click();
  await settle();
  assert.deepStrictEqual(t.box.calls, ["/api/profiles/a/branches", "/api/profiles/b/branches", "/api/came-home"]);
});

test("one copy that has no folder yet does not hide what the other one read", async () => {
  const no = () => { throw Object.assign(new Error("no private copy yet"), { status: 409 }); };
  const t = make({ profiles: TWO(), branches: { a: no, b: ANS(many(1)) } });
  await t.open("a");
  assert.deepStrictEqual(t.names(), ["box/b1"]);
  t.ctl("review", t.row("b1")).click();
  assert.deepStrictEqual(t.box.opened, [{ profile: "b", branch: "b1", of: "/r" }], "asked through the project whose list it is");
});

// --- which repo ------------------------------------------------------------------------------------------------

const THREE = [{ name: "a", clone_of: "/a" }, { name: "b", clone_of: "/b" }, { name: "c", clone_of: "/c" }, { name: "plain" }];

test("with no project named: the repo with the newest waiting branch, else work not home, else any copy; none says so", async () => {
  const at = async (repos, profiles) => {
    const t = make({ repos, profiles: profiles || THREE });
    assert.strictEqual(await t.open(), true);
    return t.run("chState.profile");
  };
  assert.strictEqual(await at([REPO(["a"], 9, { newest: 5 }), REPO(["b"], 1, { newest: 8 }), REPO(["c"], 0, { newest: 99 })]), "b");
  assert.strictEqual(await at([REPO(["gone"], 9, { newest: 9 }), REPO(["c"], 1)]), "c", "a project the list does not have cannot be shown");
  assert.strictEqual(await at([], [THREE[0], { name: "b", clone_of: "/b", not_home: NOTHOME(NH) }]), "b");
  assert.strictEqual(await at([REPO(["c"], 0, { error: "no" })]), "c", "its error is on the page");
  assert.strictEqual(await at([]), "a");
  const none = make({ profiles: [{ name: "plain" }] });
  await none.open();
  assert.deepStrictEqual(texts(none.cls("ch-msg")), ["No project here has a private copy, so there is no work to bring home."]);
  assert.strictEqual(none.el("camehome-bring").hidden, true);
});

test("the picker: every repo with work or an error, the shown one always; picking one shows it with the search and folds fresh", async () => {
  const t = make({
    profiles: THREE, repos: [REPO(["a"], 0), REPO(["b"], 500, { cut: true }), REPO(["c"], 0, { error: "bad" })],
    branches: { a: ANS(many(1)), b: ANS(many(9)) },
  });
  await t.run("chCountRead()");
  await t.open("a");
  const pick = t.el("camehome-repo");
  assert.deepStrictEqual([texts(pick.children), pick.value], [["a", "b (500+)", "c"], "a"]);
  const kept = pick.children[0];
  t.run("chPaint()");
  assert.strictEqual(pick.children[0], kept, "not built again: someone may have it open");
  t.type("b1");
  pick.value = "b";
  pick.dispatchEvent({ type: "change" });
  await settle();
  assert.deepStrictEqual([t.names().length, t.el("camehome-q").value], [5, ""]);
  assert.strictEqual(t.el("camehome-desc").textContent.endsWith("Project: b"), true);
});

test("a late answer of the repo that was left in the picker is not painted on the new one", async () => {
  let late;
  const t = make({ profiles: THREE, repos: [REPO(["a"], 1), REPO(["b"], 1)], branches: { a: () => new Promise((r) => { late = r; }), b: ANS([B(9)]) } });
  await t.run("chCountRead()");
  await t.open("a");
  t.el("camehome-repo").value = "b";
  t.el("camehome-repo").dispatchEvent({ type: "change" });
  await settle();
  late(ANS(many(3)));
  await settle();
  assert.deepStrictEqual(t.names(), ["box/b9"]);
  assert.ok(t.el("camehome-desc").textContent.endsWith("Project: b"));
  // Its return is still followed, so it may be read after the new one too.
  const again = t.reload("a");
  late(ANS(many(3)));
  await again;
  t.run("chPaint()"); // whatever paints next
  assert.deepStrictEqual(t.names(), ["box/b9"]);
});

test("the page pressed again: the repo on screen stays while it has work, and another one with work takes its place when not", async () => {
  let repos = [REPO(["a"], 1, { newest: 1 }), REPO(["b"], 1, { newest: 9 })];
  const t = make({ profiles: THREE, repos: () => repos, branches: { a: ANS(many(1)), b: ANS(many(2)) } });
  await t.run("chCountRead()");
  await t.open("a");
  await t.open();
  assert.strictEqual(t.run("chState.profile"), "a");
  repos = [REPO(["a"], 0), REPO(["b"], 1)];
  await t.run("chCountRead()");
  await t.open();
  assert.strictEqual(t.run("chState.profile"), "b");
});

// --- the way in ------------------------------------------------------------------------------------------------

test("a not-home link opens the page at that project's card, with the focus on it, once", async () => {
  const t = make({ profiles: TWO(), branches: { a: ANS(many(1)), b: ANS(many(1)) } });
  assert.strictEqual(await t.box.openSafetyHome("nothome", { profile: "b" }), true);
  await settle();
  const card = t.cls("ch-nh")[1];
  assert.deepStrictEqual(plain(card.scrolled), { block: "center" });
  assert.strictEqual(t.doc.activeElement, t.cls("ch-h", card)[0]);
  t.el("camehome-q").focus();
  t.run("chPaint()");
  assert.strictEqual(t.doc.activeElement, t.el("camehome-q"), "a later paint does not pull it back");
});

test("a not-home link while a search is on clears it, so the card is there", async () => {
  const t = make({ profiles: TWO(), branches: { a: ANS(many(1)), b: ANS(many(1)) } });
  await t.open("a");
  t.type("b1");
  await t.open("a", { at: "nothome" });
  assert.strictEqual(t.el("camehome-q").value, "");
  assert.ok(t.cls("ch-nh")[0].scrolled);
});

test("the link knew before the profile list did: the card is scrolled to when the list lands, and not after that", async () => {
  const t = make({ profiles: [{ name: "p", clone_of: "/r" }], branches: { p: ANS(many(1)) } });
  t.box.onQuiet = () => { t.box.profiles = [{ name: "p", clone_of: "/r", not_home: NOTHOME(NH) }]; };
  await t.open("p", { at: "nothome" });
  assert.ok(t.cls("ch-nh")[0].scrolled);
  const late = make({ profiles: [{ name: "p", clone_of: "/r" }], branches: { p: ANS(many(1)) } });
  await late.open("p", { at: "nothome" });
  late.box.profiles = [{ name: "p", clone_of: "/r", not_home: NOTHOME(NH) }];
  late.run("chProfiles()");
  assert.strictEqual(late.cls("ch-nh")[0].scrolled, undefined, "minutes later it takes nothing");
});

test("another page with unsaved changes is asked first, and Keep editing keeps it", async () => {
  for (const [answer, want] of [[true, true], [false, false]]) {
    const t = make({ branches: { p: ANS(many(1)) } });
    const other = t.doc.createElement("dialog");
    other.id = "audit-page";
    t.doc.body.append(other);
    t.run('openPage("audit-page"); pageLeaveHook = () => Promise.resolve(' + answer + ");");
    assert.strictEqual(await t.open("p"), want);
    assert.strictEqual(t.run("currentPage()"), want ? "camehome-page" : "audit-page");
    assert.strictEqual(t.box.calls.length > 0, want);
  }
});

test("on a phone the page never opens, nothing is read, and a not-home link goes to the editor as before", async () => {
  const t = make({ width: 700, repos: [REPO(["p"], 4)], profiles: TWO() });
  assert.strictEqual(await t.open("a"), false);
  assert.strictEqual(t.run("currentPage()"), "");
  t.run("chStart()");
  t.run('chOnSessions([]); chOnSessions([{id:"s", clone_of:"/r", return:{at:"1"}}])');
  await settle();
  assert.deepStrictEqual(t.box.calls, []);
  assert.strictEqual(t.el("side-notices").children.length, 0);
  t.box.editProfile = async (n) => { t.edited = n; };
  assert.strictEqual(await t.box.openSafetyHome("nothome", { profile: "a" }), true);
  assert.strictEqual(t.edited, "a");
});

test("a project that is gone or has no private copy opens nothing", async () => {
  const t = make({});
  assert.strictEqual(await t.open("nobody"), false);
  assert.strictEqual(await t.open("q"), false);
  assert.strictEqual(t.run("currentPage()"), "");
});

test("the review panel closing reads the list and the count: flags may have been marked there", async () => {
  const t = make({ branches: { p: ANS(many(1)) } });
  await t.open("p");
  t.box.calls.length = 0;
  t.el("handback-modal").dispatchEvent({ type: "close" });
  await settle();
  assert.deepStrictEqual(t.box.calls.sort(), ["/api/came-home", "/api/profiles/p/branches", "/api/profiles/p/kept"]);
});

// --- the count -------------------------------------------------------------------------------------------------

const notice = (t) => t.el("side-notices").children.find((n) => n.dataset.notice === "camehome");

test("the sidebar's row: plain, last, the sum over the repos, with Review; absent at zero", async () => {
  const { chNotice } = require("../static/camehomepage.js");
  const { NOTICE_ORDER } = require("../static/sidenotices.js");
  assert.strictEqual(NOTICE_ORDER[NOTICE_ORDER.length - 1], "camehome");
  const say = (...r) => { const n = chNotice(r); return n && n.text; };
  assert.strictEqual(say(REPO(["a"], 40), REPO(["b"], 7)), "47 branches came home");
  assert.strictEqual(say(REPO(["a"], 1)), "1 branch came home");
  assert.strictEqual(say(REPO(["a"], 500, { cut: true })), "500+ branches came home");
  assert.strictEqual(say(REPO(["a"], 0)), null);
  assert.strictEqual(say(REPO(["a"], 3), REPO(["b"], 9, { error: "no" })), "3 branches came home", "a repo that could not be read is left out");
  const row = chNotice([REPO(["a", "b"], 40), REPO(["c"], 7)]);
  assert.deepStrictEqual([row.tone, row.action.label, row.tip], ["plain", "Review", "a, b: 40\nc: 7"]);

  let n = 2;
  const t = make({ repos: () => [REPO(["p"], n)], branches: { p: ANS(many(2)) } });
  t.run("chStart()");
  await settle();
  assert.strictEqual(notice(t).querySelector(".ntext").textContent, "2 branches came home");
  notice(t).querySelector(".nact").click();
  await settle();
  assert.strictEqual(t.run("currentPage()"), "camehome-page");
  assert.strictEqual(t.names().length, 2);
  n = 0;
  await t.run("chCountRead()");
  assert.strictEqual(notice(t), undefined);
});

test("the count is read at load, when a return ends or a copy's session goes, every 5 minutes in front, and not in between", async () => {
  const t = make({ repos: [REPO(["p"], 1)] });
  t.run("chStart()");
  await settle();
  assert.strictEqual(t.reads("came-home"), 1);
  const poll = async (list) => { t.box.list = list; t.run("chOnSessions(list)"); await settle(); return t.reads("came-home"); };
  const S = (id, at, spawn) => ({ id, clone_of: "/r", return: at ? { at } : undefined, clone: { return: spawn ? { at: spawn } : undefined } });
  assert.strictEqual(await poll([S("s1", "t1")]), 1, "the first poll only records");
  assert.strictEqual(await poll([S("s1", "t1")]), 1);
  assert.strictEqual(await poll([S("s1", "t2")]), 2, "a return ended");
  assert.strictEqual(await poll([S("s1", "t2"), { id: "host", return: { at: "x" } }, S("s2")]), 2, "a session that has brought nothing home");
  assert.strictEqual(await poll([S("s1", "t2"), S("s2", "", "t9")]), 3, "the return at its start");
  assert.strictEqual(await poll([S("s1", "t2")]), 4, "a copy's session ended");
  const every = t.timers.find((x) => x.every);
  assert.strictEqual(every.ms, 5 * 60 * 1000);
  t.run("chCountAt = 0");
  t.doc.hidden = true;
  every.fn();
  await settle();
  assert.strictEqual(t.reads("came-home"), 4, "not behind another tab");
  t.doc.hidden = false;
  t.doc.ev.visibilitychange.forEach((fn) => fn());
  await settle();
  assert.strictEqual(t.reads("came-home"), 5, "at once when it comes back after that long");
  t.doc.ev.visibilitychange.forEach((fn) => fn());
  await settle();
  assert.strictEqual(t.reads("came-home"), 5);
});

test("a private copy that is new, renamed or gone reads the count again; any other read of the profile list does not", async () => {
  const t = make({ profiles: THREE, repos: [REPO(["a"], 5)] });
  t.run("chProfiles()");
  await settle();
  const base = t.reads("came-home");
  const after = async (list) => { t.box.profiles = list; t.run("chProfiles()"); await settle(); return t.reads("came-home") - base; };
  assert.strictEqual(await after(THREE.map((p) => Object.assign({}, p, { not_home: NOTHOME(NH) }))), 0);
  assert.strictEqual(await after([...THREE, { name: "plain2" }]), 0, "not a private copy");
  assert.strictEqual(await after(THREE.slice(1)), 1, "gone");
  assert.strictEqual(await after([{ name: "b2", clone_of: "/b" }, ...THREE.slice(2)]), 2, "renamed");
  assert.strictEqual(await after([{ name: "b2", clone_of: "/other" }, ...THREE.slice(2)]), 3, "another repo");
});

test("a return that ends while the page is open brings its branches onto it", async () => {
  let list = many(1);
  const t = make({ branches: { p: () => ANS(list) } });
  await t.open("p");
  t.run('chOnSessions([{id:"s", clone_of:"/r", return:{at:"1"}}])');
  list = many(2);
  t.run('chOnSessions([{id:"s", clone_of:"/r", return:{at:"2"}}])');
  await settle();
  assert.strictEqual(t.names().length, 2);
});

test("reads of the count do not pile up, and one asked for under another answers from after it", async () => {
  const waits = [];
  let n = 1;
  const t = chPage({ api: () => new Promise((r) => waits.push(() => r({ repos: [REPO(["p"], n)] }))) });
  const first = t.run("chCountRead()");
  for (let i = 0; i < 5; i++) t.run("chCountRead()");
  await settle();
  assert.strictEqual(waits.length, 1);
  n = 7;
  waits[0]();
  await settle();
  assert.strictEqual(waits.length, 2, "one more, for all five");
  waits[1]();
  await first;
  assert.strictEqual(t.run("chCount[0].waiting"), 7);
});

test("a count that cannot be read keeps what it said; an odd answer is not a crash", async () => {
  let ans = { repos: [REPO(["p"], 3)] };
  const t = chPage({ api: () => { if (ans === "fail") throw new Error("no"); return ans; } });
  await t.run("chCountRead()");
  for (const x of ["fail", null, {}, { repos: null }]) {
    ans = x;
    await t.run("chCountRead()");
    assert.strictEqual(notice(t).querySelector(".ntext").textContent, "3 branches came home");
  }
  ans = { repos: [null, {}, { profiles: ["p", 3], waiting: "9" }] };
  await t.run("chCountRead()");
  assert.strictEqual(notice(t), undefined);
});

test("chProjectLine: what the project page says", async () => {
  const t = make({ profiles: THREE, repos: [REPO(["a"], 47), REPO(["b"], 0), REPO(["c", "d"], 500, { cut: true, base: "dev" }), REPO(["e"], 1), REPO(["f"], 0, { error: "x" })] });
  const say = (n) => t.run("chProjectLine(" + JSON.stringify(n) + ")");
  assert.strictEqual(say("a"), "", "not read yet: nothing is claimed");
  await t.run("chCountRead()");
  assert.deepStrictEqual(["a", "b", "d", "e", "f"].map(say), ["47 branches not on main yet", "Nothing waiting", "500+ branches not on dev yet", "1 branch not on main yet", "The branches could not be read"]);
});

// --- the wiring ------------------------------------------------------------------------------------------------

test("app.js starts the count once, and hands it each sessions poll and profile list", () => {
  const app = read("app.js");
  assert.strictEqual(app.match(/\bchStart\(\)/g).length, 1);
  assert.match(app, /noteReturns\(lastSessions\);\s*\n\s*if \(typeof chOnSessions === "function"\) chOnSessions\(lastSessions\);/);
  assert.strictEqual(app.match(/chProfiles\(\)/g).length, 2, "loadProfiles and refreshProfilesQuiet");
});

test("the page's look: desktop only, on the kit's tokens, amber for flagged files alone, and nothing wider than the page", () => {
  const css = read("desktop.css").replace(/\/\*[\s\S]*?\*\//g, "");
  const rules = [...css.matchAll(/([^{}]*#camehome-page[^{}]*)\{([^}]*)\}/g)].map((m) => [m[1].trim(), m[2]]);
  assert.ok(rules.length > 20);
  for (const [sel, decl] of rules) {
    for (const s of sel.split(/,\s*(?![^()]*\))/)) if (s.includes("#camehome-page")) assert.ok(s.startsWith("#page-host > #camehome-page.as-page"), s);
    assert.doesNotMatch(decl, /#[0-9a-f]{3,8}\b|rgba?\(/i, "a colour that is not a token: " + sel);
    if (/warn|amber/.test(decl)) assert.match(sel, /\.ch-flag$/);
  }
  const has = (part, re) => assert.ok(rules.some(([s, d]) => s.endsWith(part) && re.test(d)), part + " " + re);
  has(".ch-text", /min-width: 0;.*overflow-wrap: anywhere/);
  has(".ch-own", /white-space: normal; overflow-wrap: anywhere/);
  has("#camehome-body", /position: relative;.*overflow-x: hidden/);
  for (const f of ["app.css", "phone.css", "kit.css"]) assert.ok(!/camehome-page|\.ch-/.test(read(f)), f);
  const js = read("camehomepage.js").replace(/\/\/.*$/gm, "");
  assert.ok(!/innerHTML|insertAdjacentHTML|outerHTML|showModal|openDialog/.test(js), "no markup from a string, and never a modal");
});

// --- a read that ran out of time ---------------------------------------------------------------------------------

test("a list that is not finished fills in by itself while the page is up", async () => {
  const half = ANS([B(1, { details: false, host_files: null, ahead: 0 })], { unchecked: 1, unfinished: true });
  let ans = half;
  const t = make({ branches: { p: () => ans } });
  await t.open("p");
  assert.ok(t.body().textContent.includes("files not checked"));
  const next = t.timer();
  assert.strictEqual(next.ms, 3000);
  ans = ANS(many(1));
  next.fn();
  await settle();
  assert.ok(!t.body().textContent.includes("files not checked"));
  assert.strictEqual(t.timer(), null, "complete: it stops asking");
});

test("an unfinished list is asked for five more times, and again when the page is opened again", async () => {
  const t = make({ branches: { p: ANS(many(1), { unfinished: true }) } });
  await t.open("p");
  for (let i = 0; i < 5; i++) { t.timer().fn(); await settle(); }
  assert.strictEqual(t.timer(), null);
  assert.strictEqual(t.reads("/branches"), 6);
  await t.open("p");
  assert.ok(t.timer());
});

test("only the server's word asks again, and a closed page does not ask", async () => {
  const t = make({ branches: { p: ANS([B(1, { details: false, host_files: null })], { undetailed: 1 }) } });
  await t.open("p");
  assert.strictEqual(t.timer(), null);
  const u = make({ branches: { p: ANS(many(1), { unfinished: true }) } });
  await u.open("p");
  const next = u.timer();
  u.run("closePage()");
  const was = u.reads("/branches");
  next.fn();
  await settle();
  assert.strictEqual(u.reads("/branches"), was);
});

test("an unfinished list while a return runs: one timer, and the return's own reads do not use the five up", async () => {
  let returning = true;
  const t = make({ branches: { p: () => ANS(many(1), { unfinished: true, returning }) } });
  await t.open("p");
  for (let i = 0; i < 7; i++) { t.timer().fn(); assert.strictEqual(t.timer(), null, "one timer"); await settle(); }
  returning = false;
  t.timer().fn();
  await settle();
  assert.ok(t.timer(), "the return ended: now it fills in");
});
