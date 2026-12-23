"use strict";
// boxlogin.js: the one rule for "which account the next box session of a profile uses, and whether it has a Claude token".
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const { boxLoginState, boxLoginNextAccount, boxLoginShaped, boxLoginRemember, boxLoginTarget, boxLoginUsesDefaultToken, BOX_LOGIN_PROFILE, BOX_LOGIN_ACCOUNT } = require("../static/boxlogin.js");

const STATIC = path.join(__dirname, "..", "static");

const ACCTS = [
  { name: "default", default: true, login_state: "logged_in" },
  { name: "claude-box", provider: "claude", token_secret: "ACCT_CLAUDE_BOX_TOKEN", login_state: "token" },
  { name: "work", provider: "claude", login_state: "logged_in" },
  { name: "lk", provider: "claude", token_secret: "ACCT_LK_TOKEN", login_state: "token_locked" },
];
const P = { name: "claude", claude: true, box_claude_credential: "no" };
const remembered = (acct) => ({ v: 1, profiles: { claude: { t: 1, options: {}, account: acct } } });
const none = { v: 1, profiles: {} };

test("the names batch C consumes", () => {
  assert.strictEqual(BOX_LOGIN_PROFILE, "claude");
  assert.strictEqual(BOX_LOGIN_ACCOUNT, "claude-box");
});

test("one rule: which account the next box session uses, and whether it has a token (design A, criterion 4)", () => {
  const CASES = [
    ["nothing remembered, default, no secret", P, none, "default", "none"],
    ["default with a token among the profile's secrets", { ...P, box_claude_credential: "yes" }, none, "default", "token"],
    ["default, its secret in a locked store", { ...P, box_claude_credential: "locked" }, none, "default", "locked"],
    ["remembered token account", P, remembered("claude-box"), "claude-box", "token"],
    ["remembered account with only a login on this machine", P, remembered("work"), "work", "none"],
    ["remembered account deleted: the profile's own", { ...P, account: "claude-box", box_claude_credential: "yes" }, remembered("gone"), "claude-box", "token"],
    ["remembered account deleted, profile unpinned", P, remembered("gone"), "default", "none"],
    ["profile account set, nothing remembered", { ...P, account: "work" }, none, "work", "none"],
    ["locked store", P, remembered("lk"), "lk", "locked"],
    ["no Claude login to check (a shell)", { name: "sh", box_claude_credential: "" }, none, "default", ""],
  ];
  for (const [label, p, ch, acct, state] of CASES) {
    const a = boxLoginNextAccount(p, ch, ACCTS);
    assert.strictEqual(a, acct, label);
    assert.strictEqual(boxLoginState(p, a, ACCTS), state, label);
  }
});

test("boxLoginState never guesses (R1)", () => {
  const pinned = { ...P, account: "claude-box" };
  assert.strictEqual(boxLoginState({ ...pinned, box_claude_credential: "yes" }, "default", ACCTS), "");
  assert.strictEqual(boxLoginState({ ...pinned, box_claude_credential: "no" }, "default", ACCTS), "none");
  assert.strictEqual(boxLoginState(P, "work", []), "", "the account list did not load");
  assert.strictEqual(boxLoginState({ ...P, box_claude_credential: "yes" }, "claude-box", [{ name: "claude-box", login_state: "token_unavailable" }]), "token");
});

test("boxLoginState: default's own token answers for a project pinned elsewhere that has no login of its own", () => {
  const pinned = { ...P, account: "work" };
  const st = (login_state) => boxLoginState(pinned, "default", [{ name: "default", default: true, login_state }]);
  assert.strictEqual(st("token"), "token");
  assert.strictEqual(st("token_unavailable"), "token");
  assert.strictEqual(st("token_locked"), "locked");
  assert.strictEqual(st("token_missing"), "none");
  assert.strictEqual(boxLoginState({ ...pinned, box_claude_credential: "yes" }, "default", [{ name: "default", login_state: "token" }]), "", "may be the pinned account's");
});

test("boxLoginTarget: where a pasted token goes", () => {
  const def = { name: "default", default: true };
  const work = { name: "work", provider: "claude" };
  const made = { name: "claude-box", provider: "claude", token_secret: "ACCT_CLAUDE_BOX_TOKEN" };
  assert.strictEqual(boxLoginTarget(undefined, undefined, [def]), "default");
  assert.strictEqual(boxLoginTarget("", "default", [def, work]), "default");
  assert.strictEqual(boxLoginTarget("work", undefined, [def, work, made]), "work");
  assert.strictEqual(boxLoginTarget("default", undefined, [def, made]), "default");
  assert.strictEqual(boxLoginTarget(undefined, "default", [def, made]), "claude-box");
  assert.strictEqual(boxLoginTarget(undefined, "work", [def, work]), "", "the claude-box make-or-reuse flow, as before");
  assert.strictEqual(boxLoginTarget(undefined, "claude-box", [def]), "default", "combined: not listed");
  assert.strictEqual(boxLoginTarget(undefined, "gone", [def]), "default");
});

test("boxLoginUsesDefaultToken: default has a token and the project names no Claude credential of its own", () => {
  const list = (login_state) => [{ name: "default", default: true, login_state }];
  assert.ok(boxLoginUsesDefaultToken(P, list("token")));
  assert.ok(boxLoginUsesDefaultToken({ ...P, secrets: ["OTHER"] }, list("token_locked")));
  for (const name of ["CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"]) assert.ok(!boxLoginUsesDefaultToken({ ...P, secrets: [name] }, list("token")), name);
  assert.ok(!boxLoginUsesDefaultToken(P, list("logged_in")));
  assert.ok(!boxLoginUsesDefaultToken(P, []));
});

test("boxLoginState: the other login states, an empty account name, a missing credential field", () => {
  const st = (login_state) => boxLoginState(P, "x", [{ name: "x", login_state }]);
  assert.strictEqual(st("token_missing"), "none");
  assert.strictEqual(st("logged_in"), "none");
  assert.strictEqual(st("unknown"), "none");
  assert.strictEqual(st(undefined), "none");
  assert.strictEqual(boxLoginState({ ...P, box_claude_credential: "yes" }, "", ACCTS), "token", "an empty account is the default");
  assert.strictEqual(boxLoginState({ name: "claude" }, "default", ACCTS), "", "no credential field");
  assert.strictEqual(boxLoginState(null, "default", ACCTS), "");
  assert.strictEqual(boxLoginState({ ...P, box_claude_credential: "yes", account: "default" }, "default", ACCTS), "token");
  assert.strictEqual(boxLoginState({ ...P, box_claude_credential: "weird" }, "default", ACCTS), "none", "default account, not yes/locked");
});

test("boxLoginNextAccount: own property only, bad stores", () => {
  const proto = { name: "toString", claude: true, box_claude_credential: "no" };
  assert.strictEqual(boxLoginNextAccount(proto, none, ACCTS), "default");
  assert.strictEqual(boxLoginNextAccount({ ...proto, account: "work" }, none, ACCTS), "work");
  assert.strictEqual(boxLoginNextAccount(P, null, ACCTS), "default");
  assert.strictEqual(boxLoginNextAccount(P, remembered("claude-box"), null), "default", "an account list that did not load keeps no remembered name");
});

test("boxLoginRemember keeps the profile's other choices; boxLoginShaped is init's shape", () => {
  const s0 = { v: 1, profiles: { claude: { t: 5, options: { model: "opus" }, account: "" } } };
  assert.deepStrictEqual(boxLoginRemember(s0, "claude", "claude-box", 99).profiles.claude, { t: 99, options: { model: "opus" }, account: "claude-box" });
  assert.strictEqual(s0.profiles.claude.account, "");
  assert.deepStrictEqual(boxLoginRemember(none, "claude", "claude-box", 7).profiles.claude, { t: 7, options: {}, account: "claude-box" });
  const cb = { name: "claude-box", provider: "claude" };
  assert.ok(boxLoginShaped({ ...cb, token_secret: "ACCT_CLAUDE_BOX_TOKEN" }));
  assert.ok(boxLoginShaped(cb), "no token yet: linking makes it init's shape");
  assert.ok(!boxLoginShaped({ ...cb, inherit_personal: true }));
  assert.ok(!boxLoginShaped({ ...cb, token_secret: "MY_TOKEN" }));
  assert.ok(!boxLoginShaped({ ...cb, provider: "codex" }));
  assert.ok(!boxLoginShaped(null));
});

test("boxlogin.js loads after accounts.js and spawnform.js", () => {
  const html = fs.readFileSync(path.join(STATIC, "index.html"), "utf8");
  const at = (f) => html.indexOf('<script src="/' + f + '"></script>');
  assert.ok(at("spawnform.js") > 0 && at("accounts.js") > 0 && at("boxlogin.js") > 0);
  assert.ok(at("spawnform.js") < at("accounts.js") && at("accounts.js") < at("boxlogin.js"));
});
