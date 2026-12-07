"use strict";
// AC 2 of #410 at the DOM: the REAL paintSpawnAcctHint (which draws the shared-path line first) and the REAL paintSpawnShareHint on one
// desktop New session, with a named account that has no token. Both lines show at once, each with its own button. sharehint-dom.test.js
// stubs the account painter and tierpick.test.js stubs the share painter, so neither would see one clearing or hiding the other's line.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { Node, Text } = require("./fakedom.js");

const STATIC = path.join(__dirname, "..", "static");
const read = (f) => fs.readFileSync(path.join(STATIC, f), "utf8");
const app = read("app.js");
const from = app.indexOf("function spawnAcctPasteClose()");
const acctAt = app.indexOf("function paintSpawnAcctHint()");
const to = app.indexOf("\n}\n", acctAt) + 3;
assert.ok(app.indexOf("const spawnShareCache = new Map()") > from && acctAt > from && to > acctAt, "both painters are in app.js");
// From spawnAcctPasteClose (the paste form's closer the account painter calls) through both painters.
const BLOCK = app.slice(from, to);

test("both lines show together, each keeps its own button", async () => {
  const doc = { activeElement: null };
  doc.createElement = (t) => new Node(t, doc);
  doc.createTextNode = (t) => new Text(t);
  const mk = (hidden) => { const e = doc.createElement("div"); e.hidden = hidden; return e; };
  const els = {
    "spawn-share-hint": mk(true),
    "spawn-acct-hint": mk(true),
    "spawn-acct-paste": mk(true),
    "spawn-account-row": mk(false),
    tierpick: Object.assign(mk(false), { dataset: { value: "clone" } }),
  };
  els["spawn-account"] = { value: "work" };
  const prof = { name: "p", runtime: "box", clone_of: "/home/u/repo", default_cwd: "/home/u/c/repo", clone_share: ["CLAUDE.md"], editable: true, account: "work", box_claude_credential: "no", claude: true };
  const box = {
    console, document: doc, window: { HOME_DIR: "/home/u" }, Map, Set, Promise, Array, Object, JSON, Error, AbortController,
    require: (f) => require(path.join(STATIC, f)),
    boxRuntime: "runc",
    $: (id) => els[id] || null,
    segValue: (e) => (e && e.dataset && e.dataset.value) || "",
    currentProfile: () => prof,
    drawerDesktop: () => true,
    getCwd: () => "/home/u/repo",
    accountsCache: [{ name: "work", login_state: "token_missing" }, { name: "default", login_state: "token_missing" }],
    api: async () => ({ tracked: [{ path: "CLAUDE.md", files: 1 }] }),
    syncSpawnPreview: () => {},
    boxLoginMount: () => {},
  };
  const ctx = vm.createContext(box);
  vm.runInContext(read("spawnpreview.js") + "\n" + read("tierpick.js"), ctx);
  vm.runInContext(BLOCK + "\nthis.paintSpawnAcctHint = paintSpawnAcctHint;", ctx);

  box.paintSpawnAcctHint(); // the answer is not known yet: the account line shows, the share line waits
  assert.strictEqual(els["spawn-acct-hint"].hidden, false);
  assert.strictEqual(els["spawn-share-hint"].hidden, true);
  await new Promise((r) => setImmediate(r)); // the answer lands and paints the share line

  const share = els["spawn-share-hint"];
  const acct = els["spawn-acct-hint"];
  assert.strictEqual(share.hidden, false, "the share line is visible");
  assert.strictEqual(acct.hidden, false, "the no-token line is still visible beside it");
  assert.deepStrictEqual(share.querySelectorAll("button").map((b) => b.textContent), ["Stop sharing it"]);
  assert.deepStrictEqual(acct.querySelectorAll("button").map((b) => b.textContent), ["Paste a setup-token"]);
  assert.match(share.textContent, /CLAUDE\.md is in this repo/);
  assert.match(acct.textContent, /work has no Claude token for boxes/);

  box.paintSpawnAcctHint(); // a repaint (what every Use/refresh does) leaves both in place
  assert.strictEqual(share.hidden, false);
  assert.strictEqual(acct.hidden, false);
  assert.deepStrictEqual(share.querySelectorAll("button").map((b) => b.textContent), ["Stop sharing it"]);
  assert.deepStrictEqual(acct.querySelectorAll("button").map((b) => b.textContent), ["Paste a setup-token"]);
});
