"use strict";

// The one rule behind "Claude login for boxes" (#384): which account the next box session of a profile uses, and whether
// that account has a Claude token. Pure; the DOM half lives elsewhere. Classic script: spawnform.js and accounts.js are
// loaded before it and their functions are page globals; under node they are required.

const BOX_LOGIN_PROFILE = "claude";
// init's account name (cmd/culibox/inittoken.go).
const BOX_LOGIN_ACCOUNT = "claude-box";

function blDep(name, file) {
  return typeof globalThis[name] === "function" ? globalThis[name] : require(file)[name];
}

// boxLoginState: "token" | "locked" | "none", or "" when the page cannot tell (draw nothing, never guess).
function boxLoginState(profile, account, accounts) {
  const p = profile || {};
  const cred = p.box_claude_credential;
  if (typeof cred !== "string" || cred === "") return "";
  const acct = account || "default";
  if (acct === "default") {
    if ((p.account || "default") === "default") return cred === "yes" ? "token" : cred === "locked" ? "locked" : "none";
    // Pinned elsewhere: the profile's own secrets say nothing about the default account.
    return cred === "no" ? "none" : "";
  }
  const a = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === acct);
  if (!a) return "";
  // token_unavailable is "has a token" on purpose: the spawn's own refusal names the Keychain.
  if (a.login_state === "token" || a.login_state === "token_unavailable") return "token";
  if (a.login_state === "token_locked") return "locked";
  return "none";
}

// boxLoginNextAccount: the account New session would preselect for this profile. Reuses spawnCarryPlan so it equals
// applySpawnCarry (app.js), including "remembered account deleted: falls back".
function boxLoginNextAccount(profile, choices, accounts) {
  const p = profile || {};
  const profiles = choices && choices.profiles && typeof choices.profiles === "object" ? choices.profiles : {};
  if (Object.prototype.hasOwnProperty.call(profiles, p.name)) {
    const plan = blDep("spawnCarryPlan", "./spawnform.js")(profiles[p.name], p, accounts);
    if (plan && typeof plan.account === "string" && plan.account !== "") return plan.account;
  }
  return p.account || "default";
}

// boxLoginShaped: an existing claude-box the flow may reuse, init's "shaped" test (cmd/culibox/inittoken.go) once linked.
function boxLoginShaped(a) {
  if (!a || a.provider !== "claude" || a.inherit_personal === true) return false;
  const ts = a.token_secret;
  return !ts || ts === blDep("acctTokenId", "./accounts.js")(BOX_LOGIN_ACCOUNT);
}

// boxLoginRemember: a new choices store with this account remembered for the profile, its other choices kept.
function boxLoginRemember(choices, profileName, account, nowMs) {
  const profiles = choices && choices.profiles && typeof choices.profiles === "object" ? choices.profiles : {};
  const old = Object.prototype.hasOwnProperty.call(profiles, profileName) ? profiles[profileName] : null;
  const options = old && old.options && typeof old.options === "object" ? old.options : {};
  return blDep("spawnChoicesRecord", "./spawnform.js")(choices, profileName, options, account, nowMs);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { BOX_LOGIN_PROFILE, BOX_LOGIN_ACCOUNT, boxLoginState, boxLoginNextAccount, boxLoginShaped, boxLoginRemember };
}
