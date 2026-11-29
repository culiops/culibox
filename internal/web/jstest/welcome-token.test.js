// internal/web/jstest/welcome-token.test.js
// One table feeds Welcome step 1 and the New session line (design C acceptance 4, A acceptance 4): both ask batch A's
// pure pair (boxLoginNextAccount, boxLoginState), so they cannot say different things about the same profile.
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const d = require("../static/deskshell.js");
const { boxLoginNextAccount, boxLoginState } = require("../static/boxlogin.js");
const { spawnAcctHint } = require("../static/spawnpreview.js");

const acct = (name, login_state) => ({ name, provider: "claude", login_state });
const ROWS = [
  // [label, profile, accounts, remembered, expected state]
  ["remembered token account", { name: "claude", claude: true, box_claude_credential: "no" }, [acct("default", "unknown"), acct("claude-box", "token")], "claude-box", "token"],
  ["remembered account, no token", { name: "claude", claude: true, box_claude_credential: "no" }, [acct("default", "unknown"), acct("work", "logged_in")], "work", "none"],
  ["remembered account deleted: the profile's own", { name: "claude", claude: true, account: "claude-box", box_claude_credential: "yes" }, [acct("default", "unknown"), acct("claude-box", "token")], "gone", "token"],
  ["profile account set, no remembered", { name: "claude", claude: true, account: "claude-box", box_claude_credential: "yes" }, [acct("default", "unknown"), acct("claude-box", "token")], "", "token"],
  ["default, profile secrets hold a token", { name: "claude", claude: true, box_claude_credential: "yes" }, [acct("default", "unknown")], "", "token"],
  ["default, nothing", { name: "claude", claude: true, box_claude_credential: "no" }, [acct("default", "unknown")], "", "none"],
  ["store locked", { name: "claude", claude: true, account: "claude-box", box_claude_credential: "locked" }, [acct("default", "unknown"), acct("claude-box", "token_locked")], "", "locked"],
];
const storeOf = (remembered) => ({ v: 1, profiles: remembered ? { claude: { t: 1, options: {}, account: remembered } } : {} });

test("Welcome step 1 and the New session line agree in every row", () => {
  for (const [label, profile, accounts, remembered, want] of ROWS) {
    const choices = storeOf(remembered);
    const state = d.welcomeToken({ profile, accounts, choices });
    assert.strictEqual(state, want, label);
    const chosen = boxLoginNextAccount(profile, choices, accounts); // what New session preselects
    assert.strictEqual(state, boxLoginState(profile, chosen, accounts), label + ": the same pair");
    const line = spawnAcctHint({ profile, chosen, accounts, where: { runtime: "box" } });
    assert.strictEqual(!!line && line.kind === "nologin", want === "none", label + ": the line shows exactly when Welcome says not set");
  }
});

test("nothing is claimed before the accounts list has loaded, or without a profile", () => {
  assert.strictEqual(d.welcomeToken({ profile: ROWS[0][1], accounts: [], choices: storeOf("") }), "");
  assert.strictEqual(d.welcomeToken({ profile: ROWS[0][1], accounts: null, choices: storeOf("") }), "");
  assert.strictEqual(d.welcomeToken({ profile: null, accounts: ROWS[0][2], choices: storeOf("") }), "");
  assert.strictEqual(d.welcomeToken({ profile: undefined, accounts: ROWS[0][2] }), "");
});

test("a locked store is never 'not set' in Welcome", () => {
  const [, profile, accounts, remembered] = ROWS[6];
  const st = d.welcomeToken({ profile, accounts, choices: storeOf(remembered) });
  assert.strictEqual(st, "locked");
  assert.ok(!/not set/.test(d.emptyFirstTokenLine(st).text));
});

test("a profile with no Claude login to check (box_claude_credential absent) claims nothing", () => {
  assert.strictEqual(d.welcomeToken({ profile: { name: "zsh" }, accounts: [acct("default", "unknown")], choices: storeOf("") }), "");
});
