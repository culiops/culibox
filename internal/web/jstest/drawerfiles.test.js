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
