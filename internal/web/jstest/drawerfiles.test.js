// internal/web/jstest/drawerfiles.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const d = require("../static/drawerfiles.js");

test("drawerLeavesFile: closing, switching kind or switching session leaves the drawer's file", () => {
  const files = (sid) => ({ open: "files", sessionId: sid });
  assert.equal(d.drawerLeavesFile(files("A"), { open: null, sessionId: "A" }), true, "close");
  assert.equal(d.drawerLeavesFile(files("A"), { open: "access", sessionId: "A" }), true, "kind");
  assert.equal(d.drawerLeavesFile(files("A"), files("B")), true, "session");
  assert.equal(d.drawerLeavesFile(files("A"), files("A")), false, "same");
  assert.equal(d.drawerLeavesFile({ open: "access", sessionId: "A" }, files("B")), false, "files was not open");
  assert.equal(d.drawerLeavesFile({ open: null, sessionId: null }, files("A")), false);
});

test("drawerTreeBlocked: a session whose known workspace cannot be browsed blocks the tree", () => {
  assert.equal(d.drawerTreeBlocked("A", "/tmp/ab-x/ws", false), true, "refused cwd");
  assert.equal(d.drawerTreeBlocked("A", "/h/u/ws", true), false, "rootable cwd");
  assert.equal(d.drawerTreeBlocked("A", "", false), false, "cwd not known yet: hold, do not block");
  assert.equal(d.drawerTreeBlocked(null, "/tmp/x", false), false, "a pane of files has no session workspace");
});

// Mac run 2026-11-30: after End session on the only session the dock kept showing its files until a reload. The dock
// belongs to a session; once the list no longer names it, it goes the way its pane went (a reload shows no dock either).
test("drawerGoneStep: a dock whose session left the list closes, or follows a live session in focus", () => {
  const st = (sid, open = "files") => ({ open, sessionId: sid });
  assert.equal(d.drawerGoneStep(st("A"), [], null, false), "close", "the only session ended");
  assert.equal(d.drawerGoneStep(st("A"), [{ id: "B" }], null, false), "close", "focus shows no session");
  assert.equal(d.drawerGoneStep(st("A", "access"), [{ id: "B" }], null, false), "close", "any kind of dock");
  assert.equal(d.drawerGoneStep(st("A"), [{ id: "B" }], "B", false), "follow", "focus is on a live session: show that one");
  assert.equal(d.drawerGoneStep(st("A"), [{ id: "B" }], "B", true), "follow", "the follow asks about an edit itself");
});

test("drawerGoneStep: an unsaved edit holds the dock; a listed, an ended-but-kept or an unknown session keeps it", () => {
  const st = (sid, open = "files") => ({ open, sessionId: sid });
  assert.equal(d.drawerGoneStep(st("A"), [], null, true), "hold", "a poll never asks, and never throws an edit away");
  assert.equal(d.drawerGoneStep(st("A"), [{ id: "A" }], null, false), "keep");
  assert.equal(d.drawerGoneStep(st("A"), [{ id: "A", exited: true }], null, false), "keep",
    "an ended session whose row is kept stays: its files and changes are still there to review");
  assert.equal(d.drawerGoneStep(st(null), [], null, false), "keep", "a pane of files has no session");
  assert.equal(d.drawerGoneStep({ open: null, sessionId: "A" }, [], null, false), "keep", "the dock is closed");
  assert.equal(d.drawerGoneStep(st("A"), null, null, false), "keep", "no list (a failed poll) decides nothing");
  assert.equal(d.drawerGoneStep(st("A"), [null, { id: "A" }], "A", false), "keep", "odd rows are skipped");
  assert.equal(d.drawerGoneStep(null, [], null, false), "keep");
});

test("discardAsk: the prompt names the file, exactly", () => {
  const o = d.discardAsk("app.go");
  assert.equal(o.title, "Discard unsaved changes to app.go?");
  assert.equal(o.danger, true);
  assert.equal(typeof o.confirmLabel, "string");
});

test("goToFileURL: the bounded file search, preferring the tree's root", () => {
  assert.strictEqual(d.goToFileURL("main", "/home/u/a"),
    "/api/fs/search?limit=40&q=main&prefer=%2Fhome%2Fu%2Fa");
});

test("goToFileURL: the query and the root are encoded", () => {
  assert.strictEqual(d.goToFileURL("a b&c/d", "/home/u/my proj"),
    "/api/fs/search?limit=40&q=a%20b%26c%2Fd&prefer=%2Fhome%2Fu%2Fmy%20proj");
});

test("goToFileURL: with no root there is nothing to prefer", () => {
  assert.strictEqual(d.goToFileURL("x", ""), "/api/fs/search?limit=40&q=x");
  assert.strictEqual(d.goToFileURL("x", null), "/api/fs/search?limit=40&q=x");
});

test("hitsUnderRoot keeps only paths under the root", () => {
  const hits = [
    { path: "/home/u/a/main.go", rel: "a/main.go" },
    { path: "/home/u/a/sub/x.go", rel: "a/sub/x.go" },
    { path: "/home/u/b/main.go", rel: "b/main.go" },
  ];
  assert.deepEqual(d.hitsUnderRoot(hits, "/home/u/a").map((h) => h.path),
    ["/home/u/a/main.go", "/home/u/a/sub/x.go"]);
});

test("hitsUnderRoot: root /home/u/a does NOT match /home/u/ab/x", () => {
  const hits = [{ path: "/home/u/ab/x" }, { path: "/home/u/a/x" }, { path: "/home/u/a" }];
  assert.deepEqual(d.hitsUnderRoot(hits, "/home/u/a").map((h) => h.path), ["/home/u/a/x"]);
});

test("hitsUnderRoot: a trailing slash on the root changes nothing", () => {
  const hits = [{ path: "/home/u/a/x" }, { path: "/home/u/ab/x" }];
  assert.deepEqual(d.hitsUnderRoot(hits, "/home/u/a/").map((h) => h.path), ["/home/u/a/x"]);
});

test("hitsUnderRoot: no root, no hits; bad input is empty, never a throw", () => {
  assert.deepEqual(d.hitsUnderRoot([{ path: "/x" }], ""), []);
  assert.deepEqual(d.hitsUnderRoot(null, "/home/u"), []);
  assert.deepEqual(d.hitsUnderRoot([null, {}, { path: 5 }, { path: "/home/u/a" }], "/home/u"), [{ path: "/home/u/a" }]);
});

test("hitsUnderRoot: root / holds every absolute path", () => {
  const hits = [{ path: "/home/u/a" }, { path: "/etc/x" }, { path: "/" }];
  assert.deepEqual(d.hitsUnderRoot(hits, "/").map((h) => h.path), ["/home/u/a", "/etc/x"]);
});

const sorted = (s) => [...s].sort();

test("changedSegs: the segments of an absolute path, normalized; null for anything else", () => {
  assert.deepEqual(d.changedSegs("/w//a/./b/../c.go/"), ["w", "a", "c.go"]);
  assert.deepEqual(d.changedSegs("/"), []);
  assert.deepEqual(d.changedSegs("/My Project/Tài liệu"), ["My Project", "Tài liệu"]);
  for (const p of ["", "a/b", "/..", "/a/../..", null, undefined, 7]) assert.equal(d.changedSegs(p), null, String(p));
});

test("changedSet: a changed file and each folder above it under the root, never the root", () => {
  assert.deepEqual(sorted(d.changedSet([{ path: "/w/a/b.go" }], "/w")), ["/w/a", "/w/a/b.go"]);
  assert.deepEqual(sorted(d.changedSet([{ path: "/w/a/b/c.go" }], "/w/")), ["/w/a", "/w/a/b", "/w/a/b/c.go"]);
  assert.deepEqual(sorted(d.changedSet([{ path: "/w/top.go" }, { path: "/w/a/x" }, { path: "/w/a/y" }], "/w")), ["/w/a", "/w/a/x", "/w/a/y", "/w/top.go"]);
});

test("changedSet: outside the root, the root itself and a sibling that shares its prefix are ignored", () => {
  assert.equal(d.changedSet([{ path: "/w2/x" }, { path: "/etc/x" }, { path: "/w" }, { path: "/w/" }, { path: "/" }], "/w").size, 0);
});

test("changedSet: paths are normalized before they are compared", () => {
  assert.deepEqual(sorted(d.changedSet([{ path: "/w//a/./b/../c.go/" }], "/w")), ["/w/a", "/w/a/c.go"]);
  assert.equal(d.changedSet([{ path: "/w/../etc/x" }], "/w").size, 0);
});

test("changedSet: root / holds every absolute path; a relative path is never a match", () => {
  assert.deepEqual(sorted(d.changedSet([{ path: "/a/b" }], "/")), ["/a", "/a/b"]);
  assert.equal(d.changedSet([{ path: "a/b" }], "/w").size, 0);
});

test("changedSet: no root or bad input is an empty set, never a throw", () => {
  assert.equal(d.changedSet([{ path: "/w/a" }], "").size, 0);
  assert.equal(d.changedSet(null, "/w").size, 0);
  assert.equal(d.changedSet({}, "/w").size, 0);
  assert.deepEqual(sorted(d.changedSet([null, {}, { path: 5 }, "/w/z", { path: "/w/a" }], "/w")), ["/w/a"]);
});

// --- Go to file asks the resolver (spec 5.4 point 1) ---------------------------------------------------------------

test("goWantsResolve: a path, a name, name:line yes; two words, a plain word, a version no", () => {
  for (const q of ["src/app", "docs/FEATURES.md", "app.js", "app.js:12", "app.js:12:3", "Makefile.in", "a/b/c", "x.go"]) {
    assert.equal(d.goWantsResolve(q), true, q);
  }
  for (const q of ["two words", "app.js two", "main", "v0.17.0", "1.2", "", "  ", "file.", "foo bar/baz"]) {
    assert.equal(d.goWantsResolve(q), false, JSON.stringify(q));
  }
  assert.equal(d.goWantsResolve(null), false);
});

test("goSplitLine: name:line and name:line:col split off; anything else is the token alone", () => {
  assert.deepEqual(d.goSplitLine("app.js:12:3"), { token: "app.js", line: 12, col: 3 });
  assert.deepEqual(d.goSplitLine("src/app.js:7"), { token: "src/app.js", line: 7, col: undefined });
  assert.deepEqual(d.goSplitLine("app.js"), { token: "app.js", line: undefined, col: undefined });
  assert.deepEqual(d.goSplitLine("a:b.js"), { token: "a:b.js", line: undefined, col: undefined });
});

test("goRows puts resolver rows first under Exact matches, keeps out-of-root and worktree rows, drops fuzzy duplicates", () => {
  const cands = [
    { path: "/w/src/app.js", rel: "src/app.js", worktree: "", mtime: 5, same: 0 },
    { path: "/other/app.js", rel: "app.js", worktree: "feat-x", mtime: 4, same: 0, elsewhere: true, differ: [{ path: "/z/app.js", worktree: "z", mtime: 9 }] },
  ];
  const hits = [{ path: "/w/src/app.js" }, { path: "/w/lib/app.js" }, { path: "/elsewhere/app.js" }];
  const rows = d.goRows(cands, hits, "/w", { line: 12, col: 3 });
  assert.deepEqual(rows.map((r) => r.heading ? "# " + r.label : r.path), ["# Exact matches", "/w/src/app.js", "/other/app.js", "/w/lib/app.js"]);
  assert.equal(rows[0].path, undefined, "the heading is not an option");
  assert.deepEqual({ label: rows[1].label, hint: rows[1].hint, from: rows[1].from, line: rows[1].line, col: rows[1].col },
    { label: "app.js", hint: "src/app.js", from: undefined, line: 12, col: 3 });
  assert.deepEqual({ label: rows[2].label, hint: rows[2].hint, from: rows[2].from }, { label: "app.js", hint: "app.js · feat-x", from: "feat-x" });
  assert.deepEqual(rows[2].differ, [{ path: "/z/app.js", worktree: "z", mtime: 9, rel: "app.js" }], "a different version carries the shared relative path");
  assert.deepEqual({ label: rows[3].label, hint: rows[3].hint, exact: rows[3].exact }, { label: "app.js", hint: "lib", exact: undefined });
});

test("goRows: the main checkout's copy is from \"\"; no resolver rows means no heading and today's rows", () => {
  const rows = d.goRows([{ path: "/main/a.js", rel: "a.js", worktree: "", elsewhere: true }], [], "/w");
  assert.strictEqual(rows[1].from, "");
  assert.equal(rows[1].hint, "a.js \u00b7 main checkout", "section 6: a copy from the main checkout names it");
  assert.deepEqual(d.goRows([], [{ path: "/w/a/b.go" }, { path: "/x/y.go" }], "/w"), [{ label: "b.go", hint: "a", path: "/w/a/b.go" }]);
  assert.deepEqual(d.goRows(null, null, "/w"), []);
  assert.deepEqual(d.goRows([{ nope: 1 }, null, { path: "" }], [], "/w"), [], "odd candidates are skipped, and with them the heading");
});

test("goStep: arrows skip the heading row", () => {
  const rows = d.goRows([{ path: "/a/x.js", rel: "x.js" }], [{ path: "/w/y.js" }], "/w");
  assert.equal(rows[0].heading, true);
  assert.equal(d.goStep(rows, -1, 1), 1, "down from nothing lands on the first option");
  assert.equal(d.goStep(rows, 1, 1), 2);
  assert.equal(d.goStep(rows, 2, 1), 1, "wraps past the heading");
  assert.equal(d.goStep(rows, 1, -1), 2, "up from the first option wraps to the last");
  assert.equal(d.goStep(rows, -1, -1), 2, "up from nothing lands on the last");
  assert.equal(d.goStep([], -1, 1), -1);
  assert.equal(d.goStep(d.goRows([], [], "/w"), 0, 1), -1);
});

test("drawerTreeWaits: a session neither the list nor its tab can place yet has no tree to show (#480)", () => {
  assert.strictEqual(d.drawerTreeWaits("s1", "", false), true, "not listed, no folder");
  assert.strictEqual(d.drawerTreeWaits("s1", "", true), false, "listed with no folder: there is nothing to wait for");
  assert.strictEqual(d.drawerTreeWaits("s1", "/w", false), false);
  assert.strictEqual(d.drawerTreeWaits(null, "", false), false, "a dock of no session");
});
