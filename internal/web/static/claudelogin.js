"use strict";

// The card of a Host session whose Claude login was refused: need "login" (internal/session/refusedlogin.go). Claude Code keeps a
// login that has ended and still calls it usable, so the session starts and its first message fails. The session's `login_refused` says
// how (expired, refused, none, key: an API key was), its `saved_token` what can stand in for that login:
//   checking  not known yet, nor is what was refused
//   saved     the token saved on the default account, now
//   locked    the same, once the store is unlocked
//   refused   this session already ran on that token, and it is what was refused
//   unknown   Claude did not say which login there is
//   other     the token is not for this session: `login_other` {kind, name, where} is what signs it in instead, or can send it elsewhere
//   none      (and any word this page does not know) nothing is saved, or it cannot be read
// Everything here is read at run time: openTerminal and terminalTabFor are tabs.js's, svConnected savedmodel.js's, svHoldEnter
// savedtype.js's, insertVisible and insertViewState insertvisible.js's and insertdecision.js's (not insertDecision: it refuses every need), restartSessionRun app.js's, storeFocusField store.js's.

const CLAUDE_LOGIN_HOW = {
  refused: "Claude refused the login on this machine. ",
  none: "Claude is not logged in on this machine. ",
  key: "Claude refused an API key. ",
};
// What signs a session in instead of the login: a login made in it changes nothing, so there is no button. [what happened, what to do]
const CLAUDE_LOGIN_OTHER = {
  api_key: ["Claude refused an API key", "Replace"],
  key_helper: ["Claude refused the key of a key helper", "Fix"],
  token: ["Claude refused a token from your settings", "Replace"],
  provider: ["Another provider refused this session", "Fix"],
};
// The last words are for a new login that looks the same to Claude Code: CuliBox cannot see that one.
const CLAUDE_TOKEN_UNTIL = "until you log in again or press Use my login again in Agent accounts.";
const CLAUDE_LOGIN_AGAIN_MS = 3000; // a second press of Log in this soon types nothing more

// claudeLoginOtherCard: the card of saved_token "other".
function claudeLoginOtherCard(how, expired, login, other) {
  const o = other || {};
  const at = o.name && o.where ? o.name + " in " + o.where : "";
  // Claude asks before it uses a key from the environment, and names it as its way in after a No too.
  if (o.kind === "api_key" && how !== "key") {
    return { text: "Claude could not sign in. This session has an API key" + (at ? ", " + at : "") + ". If you told Claude not to use it, log in again. If not, replace or remove the key, then start a new session.", acts: [login] };
  }
  const k = Object.hasOwn(CLAUDE_LOGIN_OTHER, o.kind || "") ? CLAUDE_LOGIN_OTHER[o.kind] : null;
  if (k) return { text: k[0] + ", not your Claude login. " + (at ? "This session uses " + at + ". " : "") + k[1] + " or remove it, then start a new session.", acts: [] };
  const why = o.kind === "route" && at ? at + " can send it to another address."
    : o.kind === "unknown" && at ? at + " picks the folder Claude uses, so CuliBox could not check where the token would go." // the one thing of this kind that has a name
    : o.where ? "CuliBox could not check " + o.where + " for another address."
    : "CuliBox does not know this way to sign in.";
  return { text: expired + "Log in again. The saved token is not offered: " + why, acts: [login] };
}

// claudeLoginCard(s, {phone}) -> {text, acts: [{act, label, title}]}, the first act the one that gets the session going soonest.
function claudeLoginCard(s, opts) {
  const login = { act: "login", label: "Log in", title: "Types /login at this session's prompt. You press Enter." };
  const how = (s && s.login_refused) || "";
  const expired = CLAUDE_LOGIN_HOW[how] || "The Claude login on this machine has expired. ";
  const again = how === "none" ? "" : " again";
  switch (s && s.saved_token) {
    case "checking":
      return { text: "Claude could not sign in. Checking which login this session uses\u2026", acts: [] };
    case "unknown":
      return { text: "Claude could not sign in, and did not say which login this session uses. Log in again.", acts: [login] };
    case "other":
      return claudeLoginOtherCard(how, expired, login, s.login_other);
    case "saved":
      // Said in the sentence too: a phone shows no title.
      return { text: expired + "Use the token you saved (new Host sessions will use it too), or log in" + again + ".", acts: [
        { act: "token", label: "Use the saved token", title: "Restarts this session in the same conversation. New Host sessions use the token too, " + CLAUDE_TOKEN_UNTIL }, login] };
    case "locked":
      // The phone's one passphrase form is the banner (renderStoreBody says the same).
      if (opts && opts.phone) return { text: expired + "Unlock the store in the banner at the top of the page to use the token you saved, or log in" + again + ".", acts: [login] };
      return { text: expired + "Unlock the store to use the token you saved, or log in" + again + ".", acts: [{ act: "unlock", label: "Unlock\u2026", title: "Focus the passphrase field in the sidebar" }, login] };
    case "refused":
      // No Log in here: this session has the token, which wins over a login made in it.
      return { text: "Claude refused the token you saved. Replace it in Agent accounts, then start a new session.", acts: [{ act: "accounts", label: "Agent accounts", title: "Open Settings, Agent accounts" }] };
  }
  return { text: expired + "Log in" + again + ".", acts: [login] };
}

const claudeTokenRuns = new Set();    // sessions whose Use the saved token is on its way
const claudeLoginTyped = new Map();   // session id -> when Log in typed

// claudeUseSavedToken: the session goes on with its conversation on the saved token. The server sets the login aside, ends the agent and
// starts it again; the new session takes the tab's place, as after Restart.
async function claudeUseSavedToken(s) {
  if (claudeTokenRuns.has(s.id)) return;
  claudeTokenRuns.add(s.id);
  const name = s.name || s.id;
  const done = pendingToast("Restarting " + name + " with the saved token\u2026");
  let ns = null;
  try { ns = await restartSessionRun(s, "use-saved-token"); } finally {
    claudeTokenRuns.delete(s.id);
    done();
  }
  // signed_in: what the new session really signs in with (Info.SignedIn).
  if (!ns) return;
  if (ns.signed_in === "token") showToast(name + " goes on with the saved token. New Host sessions use it too, " + CLAUDE_TOKEN_UNTIL);
  else if (ns.signed_in === "new_login") showToast("You have logged in since, so " + name + " goes on with your login. The saved token was not needed.");
  else showToast(name + " started again, but not with the saved token. Check it in Agent accounts.", { error: true });
}

// claudeTypeLogin puts /login at the prompt the person sees; they press Enter. The refusal ended the agent's turn, so the prompt is there.
function claudeTypeLogin(s) {
  const now = Date.now();
  if (now - (claudeLoginTyped.get(s.id) || 0) < CLAUDE_LOGIN_AGAIN_MS) return;
  svHoldEnter(); // the Enter that pressed the button is not the one that sends it
  const name = s.name || s.id;
  openTerminal(s.id, name, { agent: true }); // over a shell that fills the pane
  const t = terminalTabFor(s.id);
  if (!t || !svConnected(s, t) || !insertVisible(insertViewState(t, name)).ok || !t.sendText("/login")) {
    showToast("Type /login in " + name + ", then press Enter.");
    return;
  }
  claudeLoginTyped.set(s.id, now);
  t.term.scrollToBottom();
  t.grabFocus();
  showToast("/login is at " + name + "'s prompt. Press Enter to log in.");
}

// renderClaudeLoginBody: the body of the ask strip (tabs.js buildNeedStrip), whose label already says "Claude login".
function renderClaudeLoginBody(s, opts) {
  const c = claudeLoginCard(s, opts);
  const el = (tag, cls, text) => { const n = document.createElement(tag); n.className = cls; if (text) n.textContent = text; return n; };
  const body = el("div", "nbody storecard");
  const row = el("div", "nacts");
  c.acts.forEach((a, i) => {
    const b = el("button", i === 0 ? "btn btn-sm pri" : "btn btn-sm", a.label);
    b.type = "button";
    b.title = a.title;
    if (a.act === "token") b.disabled = claudeTokenRuns.has(s.id);
    b.onclick = async (e) => {
      e.stopPropagation();
      if (a.act === "login") claudeTypeLogin(s);
      else if (a.act === "unlock") storeFocusField();
      else if (a.act === "accounts") openSettings("accounts");
      else {
        b.disabled = true;
        try { await claudeUseSavedToken(s); } finally { b.disabled = claudeTokenRuns.has(s.id); }
      }
    };
    row.appendChild(b);
  });
  body.append(el("div", "storetxt", c.text));
  if (c.acts.length) body.append(row);
  return body;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { claudeLoginCard };
}
