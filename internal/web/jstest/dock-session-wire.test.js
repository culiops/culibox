// Mac run 2026-11-30, source pins for wiring a node test cannot run (app.js and filesdrawer.js need the whole page):
// - a session in a folder typed through a link (macOS /tmp -> /private/tmp) roots the Files dock at its resolved
//   spelling: every place that roots the tree from a session record passes the record's cwd_resolved on
//   (treefollow.test.js runs the rule, treeCwd; terminal-tab.test.js the tab's copy of it);
// - the dock leaves a session the list no longer names (drawerfiles.test.js runs the rule, drawerGoneStep).
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const stripComments = (s) => s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
// fnBody: the source of `function name(` up to the next top-level function.
const fnBody = (src, name) => {
  const at = src.indexOf("function " + name + "(");
  assert.ok(at >= 0, name + " is defined");
  const next = src.indexOf("\nfunction ", at + 1);
  return src.slice(at, next < 0 ? undefined : next);
};

test("the dock's can't-be-browsed verdict reads the session's resolved spelling", () => {
  const js = stripComments(read("filesdrawer.js"));
  const where = fnBody(js, "drawerSessionWhere");
  assert.match(where, /resolved: t\.cwdResolved \|\| ""/, "the terminal's copy");
  assert.match(where, /resolved: \(s && s\.cwd_resolved\) \|\| ""/, "else the list's record");
  const paint = fnBody(js, "drawerPaint");
  assert.match(paint, /rootableCwd\(where\.cwd, undefined, where\.resolved\)/);
});

test("drawerRootTree and the phone's Files action root at treeCwd of the record, with its cwd_resolved", () => {
  const js = stripComments(read("app.js"));
  const root = fnBody(js, "drawerRootTree");
  assert.match(root, /treeCwd\(s\.cwd, undefined, s\.cwd_resolved\)/);
  assert.doesNotMatch(root, /rootableCwd\(s\.cwd\)/, "no textual-only check of the typed cwd is left");
  assert.match(js, /files: \(\) => \{[\s\S]*?treeCwd\(s\.cwd, undefined, s\.cwd_resolved\)[\s\S]*?setMobileScreen\("files"\)/);
});

test("every session list runs the gone check after the pin check, and it acts only on drawerGoneStep's answer", () => {
  const js = stripComments(read("app.js"));
  const pin = js.indexOf("drawerPinCheck();");
  const gone = js.indexOf("drawerGoneCheck();");
  assert.ok(pin > 0 && gone > pin, "drawerGoneCheck() runs right after drawerPinCheck() in refreshSessions");
  const body = fnBody(js, "drawerGoneCheck");
  assert.match(body, /if \(!drawerState\.open \|\| !drawerState\.sessionId\) return;/, "a closed dock costs nothing per poll");
  assert.match(body, /drawerGoneStep\(drawerState, lastSessions, term \? term\.id : null, typeof drawerHasUnsaved === "function" && drawerHasUnsaved\(\)\)/);
  assert.match(body, /step === "follow"\) syncFocusedTree\(\)/);
  assert.match(body, /step === "close"\) closeDrawerFor\(drawerState\.sessionId\)/);
});
