"use strict";
// The one mapping from a resolver candidate to open options (viewerpath.js), shared by a terminal link click
// (termResolvedOpen), Go to file rows (goRows) and the picked row's different versions (drawerGoDiffer).
const test = require("node:test");
const assert = require("node:assert");
const { vpCandWithRel, vpCandOpts } = require("../static/viewerpath.js");
const { termResolvedOpen } = require("../static/terminal-tab.js");

const DIFFER = [{ path: "/z/a.js", worktree: "z", mtime: 9 }];

test("vpCandWithRel adds the candidate's rel to each different version, and leaves others alone", () => {
  const c = { path: "/w/a.js", rel: "src/a.js", differ: DIFFER };
  assert.deepEqual(vpCandWithRel(c).differ, [{ path: "/z/a.js", worktree: "z", mtime: 9, rel: "src/a.js" }]);
  assert.deepEqual(c.differ, DIFFER, "the input is not changed");
  const plain = { path: "/w/a.js", rel: "a.js" };
  assert.strictEqual(vpCandWithRel(plain), plain);
  const empty = { path: "/w/a.js", differ: [] };
  assert.strictEqual(vpCandWithRel(empty), empty);
});

test("vpCandOpts: from only when the file was found elsewhere (\"\" is the main checkout); differ when listed", () => {
  const c = { path: "/o/a.js", rel: "a.js", worktree: "feat-x" };
  assert.deepEqual(vpCandOpts(c, false), {});
  assert.deepEqual(vpCandOpts(c, true), { from: "feat-x" });
  assert.deepEqual(vpCandOpts({ path: "/m/a.js", worktree: "" }, true), { from: "" });
  assert.deepEqual(vpCandOpts({ path: "/m/a.js" }, true), { from: "" }, "no worktree text: the main checkout");
  assert.deepEqual(vpCandOpts({ path: "/w/a.js", rel: "a.js", differ: DIFFER }, false), { differ: [{ path: "/z/a.js", worktree: "z", mtime: 9, rel: "a.js" }] });
});

test("termResolvedOpen uses the shared mapping: one candidate opens it, several make a pick with rel on each differ", () => {
  const at = { line: 4, col: 2 };
  const one = termResolvedOpen({ candidates: [{ path: "/o/a.js", rel: "a.js", worktree: "wt", differ: DIFFER }], elsewhere: true }, "/w", "a.js", at);
  assert.deepEqual(one, { path: "/o/a.js", opts: { line: 4, col: 2, from: "wt", differ: [{ path: "/z/a.js", worktree: "z", mtime: 9, rel: "a.js" }] } });
  const here = termResolvedOpen({ candidates: [{ path: "/w/a.js", rel: "a.js" }], elsewhere: false }, "/w", "a.js", at);
  assert.deepEqual(here, { path: "/w/a.js", opts: { line: 4, col: 2 } });
  const many = termResolvedOpen({ candidates: [{ path: "/w/a/x.js", rel: "a/x.js", differ: DIFFER }, { path: "/w/b/x.js", rel: "b/x.js" }], more: true }, "/w/", "./x.js", at);
  assert.equal(many.path, "/w/x.js");
  assert.deepEqual(many.opts.pick.items[0].differ, [{ path: "/z/a.js", worktree: "z", mtime: 9, rel: "a/x.js" }]);
  assert.deepEqual([many.opts.pick.more, many.opts.pick.elsewhere], [true, false]);
  assert.equal(termResolvedOpen({ candidates: [] }, "/w", "x", at), null);
});
