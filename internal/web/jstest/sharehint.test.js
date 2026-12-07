"use strict";
// spawnShareHint / shareRemoveBody (#410): the New session line for a shared read-only path the repo already tracks.
const test = require("node:test");
const assert = require("node:assert");
const { spawnShareHint, shareRemoveBody, spawnAcctHint } = require("../static/spawnpreview.js");

const prof = (over) => Object.assign({ name: "p", runtime: "box", clone_of: "/r", clone_share: ["CLAUDE.md"], editable: true }, over);
const t1 = [{ path: "CLAUDE.md", files: 1 }];

test("one path, editable: names it, Stop sharing it", () => {
  assert.deepStrictEqual(spawnShareHint({ profile: prof(), isClone: true, tracked: t1 }), {
    paths: ["CLAUDE.md"],
    text: " is in this repo, so the copy already has it. Shared read-only, the box cannot change it.",
    action: "stop",
    label: "Stop sharing it",
  });
});

test("two paths: them wording", () => {
  const h = spawnShareHint({ profile: prof({ clone_share: ["CLAUDE.md", "docs"] }), isClone: true, tracked: [{ path: "CLAUDE.md", files: 1 }, { path: "docs", files: 4 }] });
  assert.deepStrictEqual(h.paths, ["CLAUDE.md", "docs"]);
  assert.strictEqual(h.text, " are in this repo, so the copy already has them. Shared read-only, the box cannot change them.");
  assert.strictEqual(h.label, "Stop sharing them");
  assert.strictEqual(h.action, "stop");
});

test("a profile that cannot be edited gets Open the project", () => {
  const h = spawnShareHint({ profile: prof({ editable: false }), isClone: true, tracked: t1 });
  assert.strictEqual(h.action, "open");
  assert.strictEqual(h.label, "Open the project");
  assert.deepStrictEqual(h.paths, ["CLAUDE.md"]);
});

test("nothing to say: not a clone card, answer unknown or empty, no clone_share", () => {
  assert.strictEqual(spawnShareHint({ profile: prof(), isClone: false, tracked: t1 }), null);
  assert.strictEqual(spawnShareHint({ profile: prof(), isClone: true, tracked: null }), null);
  assert.strictEqual(spawnShareHint({ profile: prof(), isClone: true, tracked: [] }), null);
  assert.strictEqual(spawnShareHint({ profile: prof({ clone_share: undefined }), isClone: true, tracked: t1 }), null);
  assert.strictEqual(spawnShareHint({ profile: prof({ clone_share: [] }), isClone: true, tracked: t1 }), null);
  assert.strictEqual(spawnShareHint({ isClone: true, tracked: t1 }), null);
  assert.strictEqual(spawnShareHint(), null);
});

test("a tracked entry the profile no longer shares (a stale answer) is left out", () => {
  const h = spawnShareHint({ profile: prof({ clone_share: ["CLAUDE.md"] }), isClone: true, tracked: [{ path: "CLAUDE.md", files: 1 }, { path: "docs", files: 2 }] });
  assert.deepStrictEqual(h.paths, ["CLAUDE.md"]);
  assert.strictEqual(h.label, "Stop sharing it");
  assert.strictEqual(spawnShareHint({ profile: prof({ clone_share: ["other"] }), isClone: true, tracked: t1 }), null);
});

test("junk in the answer is ignored", () => {
  assert.strictEqual(spawnShareHint({ profile: prof(), isClone: true, tracked: [null, 3, {}, { path: 5 }] }), null);
  assert.strictEqual(spawnShareHint({ profile: prof(), isClone: true, tracked: "x" }), null);
});

test("AC 2: the no-login line and the share line are produced together, each with its own action", () => {
  const p = prof({ account: "work", box_claude_credential: "no", claude: true });
  const accounts = [{ name: "work", login_state: "token_missing" }, { name: "default", login_state: "token_missing" }];
  const acct = spawnAcctHint({ profile: p, chosen: "work", accounts, where: { runtime: "box", clone: true } });
  assert.strictEqual(acct.kind, "nologin");
  const share = spawnShareHint({ profile: p, isClone: true, tracked: t1 });
  assert.ok(share);
  assert.strictEqual(share.action, "stop");
});

test("shareRemoveBody drops the paths from a copy, and the key when none is left", () => {
  const doc = { clone_share: ["CLAUDE.md", "docs"], rev: "r" };
  const out = shareRemoveBody(doc, ["CLAUDE.md"]);
  assert.deepStrictEqual(out.clone_share, ["docs"]);
  assert.strictEqual(out.rev, "r");
  assert.deepStrictEqual(doc, { clone_share: ["CLAUDE.md", "docs"], rev: "r" });
  const none = shareRemoveBody(doc, ["CLAUDE.md", "docs"]);
  assert.strictEqual("clone_share" in none, false);
  assert.strictEqual(none.rev, "r");
  assert.deepStrictEqual(doc.clone_share, ["CLAUDE.md", "docs"]);
  assert.deepStrictEqual(shareRemoveBody({ rev: "r" }, ["x"]), { rev: "r" });
});
