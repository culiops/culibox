"use strict";

// The card of a Host session whose Claude login was refused: need "login" (internal/session/refusedlogin.go). Claude Code keeps a
// login that has ended and still calls it usable, so the session starts and its first message fails. The session's `saved_token` says
// what can stand in for that login:
//   saved     the token saved on the default account, now
//   locked    the same, once the store is unlocked
//   refused   this session already ran on that token, and it is what was refused
//   none      (and any word this page does not know) nothing is saved, or it cannot be read
// Everything here is read at run time: openTerminal and terminalTabFor are tabs.js's, svConnected savedmodel.js's, svHoldEnter
// savedtype.js's, insertVisible and insertViewState insertvisible.js's and insertdecision.js's (not insertDecision: it refuses every need), restartSessionRun app.js's, storeFocusField store.js's.

const CLAUDE_LOGIN_EXPIRED = "The Claude login on this machine has expired. ";
// The last words are for a new login that looks the same to Claude Code: CuliBox cannot see that one.
const CLAUDE_TOKEN_UNTIL = "until you log in again or press Use my login again in Agent accounts.";
const CLAUDE_LOGIN_AGAIN_MS = 3000; // a second press of Log in this soon types nothing more

// claudeLoginCard(s, {phone}) -> {text, acts: [{act, label, title}]}, the first act the one that gets the session going soonest.
function claudeLoginCard(s, opts) {
  const login = { act: "login", label: "Log in", title: "Types /login at this session's prompt. You press Enter." };
  switch (s && s.saved_token) {
    case "saved":
      return { text: CLAUDE_LOGIN_EXPIRED + "Use the token you saved, or log in again.", acts: [
        { act: "token", label: "Use the saved token", title: "Restarts this session in the same conversation. New Host sessions use the token too, " + CLAUDE_TOKEN_UNTIL }, login] };
    case "locked":
      // The phone's one passphrase form is the banner (renderStoreBody says the same).
      if (opts && opts.phone) return { text: CLAUDE_LOGIN_EXPIRED + "Unlock the store in the banner at the top of the page to use the token you saved, or log in again.", acts: [login] };
      return { text: CLAUDE_LOGIN_EXPIRED + "Unlock the store to use the token you saved, or log in again.", acts: [{ act: "unlock", label: "Unlock\u2026", title: "Focus the passphrase field in the sidebar" }, login] };
    case "refused":
      // No Log in here: this session has the token, which wins over a login made in it.
      return { text: "Claude refused the token you saved. Replace it in Agent accounts, then start a new session.", acts: [{ act: "accounts", label: "Agent accounts", title: "Open Settings, Agent accounts" }] };
  }
  return { text: CLAUDE_LOGIN_EXPIRED + "Log in again.", acts: [login] };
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
  body.append(el("div", "storetxt", c.text), row);
  return body;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { claudeLoginCard };
}
