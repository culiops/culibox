// Task 10 (phone kit): the phone's Files tree shows the dock's changed-file marks for the session the screen was opened for
// (or the focused terminal it follows); a root picked by hand shows none. dotsSessionFor is the pure rule
// (drawerfiles.js); the vm harness runs filesdrawer.js's own drawerPaintChanged / drawerLoadChanged / mobileFilesSet
// over stubs; the rest are source pins for wiring a node test cannot run (app.js, tabs.js and filetree.js need the page).
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const d = require("../static/drawerfiles.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");

test("dotsSessionFor: the dock's session on the desktop dock, the screen's on a phone, else none", () => {
  assert.equal(d.dotsSessionFor({ drawerOwns: true, drawerSid: "a", mobile: false, mobileSid: "b" }), "a");
  assert.equal(d.dotsSessionFor({ drawerOwns: false, drawerSid: "a", mobile: true, mobileSid: "b" }), "b");
  assert.equal(d.dotsSessionFor({ drawerOwns: false, mobile: true, mobileSid: null }), null);
  assert.equal(d.dotsSessionFor({ drawerOwns: false, mobile: false, mobileSid: "b" }), null);
  assert.equal(d.dotsSessionFor({ drawerOwns: true, drawerSid: null, mobile: false, mobileSid: "b" }), null, "a pane of files has no session");
  assert.equal(d.dotsSessionFor({}), null);
  assert.equal(d.dotsSessionFor(), null);
});

// The slice of filesdrawer.js from the changed-file state to the Go to file section, run over stubs.
function harness({ mobile = true, owns = false, files = [{ path: "/r/a.txt" }], root = "/r" } = {}) {
  const src = read("filesdrawer.js");
  const from = src.indexOf("let drawerChangedFiles");
  const to = src.indexOf("// --- Go to file");
  assert.ok(from > 0 && to > from, "the changed-file section is found");
  const calls = [];
  const fetched = [];
  const ctx = {
    ftPaintChanged: (set) => calls.push(set),
    ftRoot: () => root,
    fetch: async (url) => { fetched.push(url); return { url }; },
    accReadReply: async () => ({ files }),
    mobileActive: () => mobile,
    drawerOwnsFileClicks: () => owns,
    drawerState: { sessionId: null, open: null },
    dockRender: () => {},
    dockChangesRender: () => {},
    window: { innerWidth: mobile ? 390 : 1280 },
    innerWidth: mobile ? 390 : 1280,
  };
  vm.createContext(ctx);
  vm.runInContext(read("drawerfiles.js"), ctx);
  // let/const stay in the script scope of the context: expose the pieces the test reads through a function.
  vm.runInContext(src.slice(from, to) + "\nthis.__api = { mobileFilesSet, drawerPaintChanged, drawerChangedFiles };", ctx);
  return { ctx, calls, fetched, api: ctx.__api };
}
const settle = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };

test("mobileFilesSet(sid) loads the session's changes and marks them; mobileFilesSet(null) takes them off", async () => {
  const h = harness();
  h.api.mobileFilesSet("s1");
  await settle();
  assert.deepEqual(h.fetched, ["/api/sessions/s1/activity?limit=1"]);
  const last = h.calls[h.calls.length - 1];
  assert.ok(last && last.has("/r/a.txt"), "the file is marked");
  h.api.mobileFilesSet(null);
  assert.equal(h.calls[h.calls.length - 1], null, "a root picked by hand shows none");
});

test("mobileFilesSet(sid) shows the marks already known at once, and a null never asks", async () => {
  const h = harness();
  h.api.mobileFilesSet("s1");
  await settle();
  h.api.mobileFilesSet(null);
  const asked = h.fetched.length;
  h.api.mobileFilesSet(null);
  assert.equal(h.fetched.length, asked, "no sid, no request");
  h.api.mobileFilesSet("s1");
  const last = h.calls[h.calls.length - 1];
  assert.ok(last && last.has("/r/a.txt"), "painted from what is known before the answer lands");
});

test("a reply for a screen that moved on (another session, or none) is dropped", async () => {
  const h = harness();
  h.api.mobileFilesSet("s1");
  h.api.mobileFilesSet(null); // picked by hand before the answer landed
  await settle();
  assert.equal(h.calls[h.calls.length - 1], null);
  assert.equal(h.api.drawerChangedFiles.has("s1"), false, "the stale answer is not kept");
});

test("on a desktop with no dock showing Files, mobileFilesSet marks nothing", async () => {
  const h = harness({ mobile: false, owns: false });
  h.api.mobileFilesSet("s1");
  await settle();
  assert.ok(h.calls.every((c) => c === null), "every paint is the no-marks paint");
});

test("the callers: the sheet's phone Files action, the root picker's pick, the focus follow", () => {
  const app = stripComments(read("app.js"));
  assert.match(app, /files: \(\) => \{[\s\S]*?mobileFilesSet\(s\.id\);[\s\S]*?setMobileScreen\("files"\)/);
  const tree = stripComments(read("filetree.js"));
  assert.match(tree, /onPick: async \(path\) => \{[^}]*mobileFilesSet\(null\)[^}]*setFtRoot\(path\)/);
  const tabs = stripComments(read("tabs.js"));
  const at = tabs.indexOf("function syncFocusedTree(");
  const body = tabs.slice(at, tabs.indexOf("\nfunction ", at + 1));
  assert.match(body, /mobileActive\(window\.innerWidth\)/, "phone only");
  assert.match(body, /mobileFilesSet\(/);
  // The dock keeps its marks whatever the root; changedSet already filters them by root. A viewer tab leaves the phone's marks as they
  // are: the only call names a terminal's session, never null.
  assert.match(body, /tab && tab\.kind === "terminal"[^)]*\)\s*\{?\s*mobileFilesSet\(tab\.id\)/);
  assert.doesNotMatch(body, /mobileFilesSet\([^)]*\?[^)]*null/, "a viewer's folder must not clear the marks");
});
