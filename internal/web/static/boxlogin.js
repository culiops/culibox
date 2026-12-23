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
    // Pinned elsewhere: "no" means no secret, so default's own token is all a box would have. Anything else may be the
    // pinned account's.
    return cred === "no" ? boxLoginDefaultToken(accounts) || "none" : "";
  }
  const a = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === acct);
  if (!a) return "";
  // token_unavailable is "has a token" on purpose: the spawn's own refusal names the Keychain.
  if (a.login_state === "token" || a.login_state === "token_unavailable") return "token";
  if (a.login_state === "token_locked") return "locked";
  return "none";
}

// boxLoginDefaultToken: the state of default's own token, "token" | "locked", or "" (none, or the list is not loaded).
function boxLoginDefaultToken(accounts) {
  const a = (Array.isArray(accounts) ? accounts : []).find((x) => !!x && x.name === "default");
  const st = a ? a.login_state : "";
  if (st === "token" || st === "token_unavailable") return "token";
  return st === "token_locked" ? "locked" : "";
}

// boxLoginUsesDefaultToken: a box of this profile on default signs in with default's token. A Claude credential among the
// project's own secrets wins over it (secretchain.ClaudeCredSecrets).
function boxLoginUsesDefaultToken(profile, accounts) {
  const own = profile && Array.isArray(profile.secrets) ? profile.secrets : [];
  return boxLoginDefaultToken(accounts) !== "" && !own.includes("CLAUDE_CODE_OAUTH_TOKEN") && !own.includes("ANTHROPIC_API_KEY");
}

// boxLoginTarget: where a pasted token goes. `account` is the row the form was opened on, `forAccount` the account the
// project signs in with. Returns an account name ("default" has its own request), or "" for the claude-box make-or-reuse
// flow. The claude-box init made keeps the token until it is combined (a combined one is not listed), as init does, so the
// two tokens do not drift apart.
function boxLoginTarget(account, forAccount, accounts) {
  if (account) return account;
  const list = Array.isArray(accounts) ? accounts : [];
  const find = (n) => list.find((x) => !!x && x.name === n);
  const made = find(BOX_LOGIN_ACCOUNT);
  if (made && made.provider === "claude" && made.token_secret === blDep("acctTokenId", "./accounts.js")(BOX_LOGIN_ACCOUNT)) return BOX_LOGIN_ACCOUNT;
  if (forAccount && forAccount !== "default" && find(forAccount)) return "";
  return "default";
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
// `name` is the account the token will go on (default claude-box): its own token id is the one that counts as init's shape.
function boxLoginShaped(a, name) {
  if (!a || a.provider !== "claude" || a.inherit_personal === true) return false;
  const ts = a.token_secret;
  return !ts || ts === blDep("acctTokenId", "./accounts.js")(name || BOX_LOGIN_ACCOUNT);
}

// boxLoginRemember: a new choices store with this account remembered for the profile, its other choices kept.
function boxLoginRemember(choices, profileName, account, nowMs) {
  const profiles = choices && choices.profiles && typeof choices.profiles === "object" ? choices.profiles : {};
  const old = Object.prototype.hasOwnProperty.call(profiles, profileName) ? profiles[profileName] : null;
  const options = old && old.options && typeof old.options === "object" ? old.options : {};
  return blDep("spawnChoicesRecord", "./spawnform.js")(choices, profileName, options, account, nowMs);
}

// ---- DOM (browser only) -----------------------------------------------------
// Declarations stay top-level so the other page scripts can see them. The page globals used below (api, storeState,
// credView, accountsCache, ...) are declared by the scripts loaded before this one and read only when a function runs.

const BOX_LOGIN_HELP = "Run `claude setup-token` in a terminal where Claude Code is installed. It opens a browser to sign in and prints a token.";
const BOX_LOGIN_HELP_ELSEWHERE = "On a machine with no browser, run it on your laptop and paste the result here.";
// Said wherever the token is the person's own (init says the same): a token for another account goes on a named account.
const BOX_LOGIN_SIGNIN = "Sign in with the Claude account you use in your terminal.";
const BOX_LOGIN_STORE_LEAD = "The token is kept in the encrypted store. Create it first.";
const BOX_LOGIN_NAME_BODY = "An account named claude-box already exists and is set up another way, so it is left as it is. Name the new account: lowercase letters, digits and '-'.";
// account.ValidName (Go): the server refuses anything else, so a bad name is caught before the token is stored.
const BOX_LOGIN_NAME_RE = /^[a-z0-9][a-z0-9-]{0,31}$/;

function boxLoginEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}

// boxLoginNow: the account the profile's next box session uses and whether it has a Claude token (the one rule, over the page's
// account list and the remembered choices). { account: "", state: "" } for no profile; state "" is "cannot tell".
function boxLoginNow(profile) {
  if (!profile) return { account: "", state: "" };
  let raw = null;
  try { raw = localStorage.getItem(SPAWN_CHOICES_KEY); } catch (_) {}
  const account = boxLoginNextAccount(profile, spawnChoicesRead(raw), accountsCache);
  return { account, state: boxLoginState(profile, account, accountsCache) };
}

// boxLoginHelpNode: the help sentence with its backticked command in a <code>, all as text nodes.
function boxLoginHelpNode(own) {
  const p = boxLoginEl("p", "hint");
  [BOX_LOGIN_HELP, own ? BOX_LOGIN_SIGNIN : "", BOX_LOGIN_HELP_ELSEWHERE].filter(Boolean).join(" ").split("`").forEach((part, i) => {
    if (i % 2) p.appendChild(boxLoginEl("code", "", part));
    else if (part) p.appendChild(document.createTextNode(part));
  });
  return p;
}

// boxLoginRememberWrite: the account is what New session starts on next time; the profile itself is never written.
function boxLoginRememberWrite(profileName, account) {
  try {
    const cur = spawnChoicesRead(localStorage.getItem(SPAWN_CHOICES_KEY));
    localStorage.setItem(SPAWN_CHOICES_KEY, JSON.stringify(boxLoginRemember(cur, profileName, account, Date.now())));
  } catch (_) { /* storage off: the account is simply not remembered */ }
}

// boxLoginGuard: Enter inside the component is the component's own and goes no further. It opens inside other forms (New session's
// <form id=spawn>): an Enter that bubbled out would submit that form, or reach the dialog's Start shortcut (Ctrl/Cmd+Enter), and start
// a session while a token is being pasted or the store made. The root listener runs after the fields' own handlers (bubble order), so
// the token field's Enter still saves. A button keeps its own Enter (it activates on keydown; it is type=button, so it submits nothing).
function boxLoginGuard(root) {
  root.addEventListener("keydown", (e) => {
    if (e.key !== "Enter") return;
    if (e.target && e.target.tagName === "BUTTON") return;
    e.preventDefault();
    e.stopPropagation();
  });
  return root;
}

function boxLoginFind(name) {
  return (Array.isArray(accountsCache) ? accountsCache : []).find((x) => !!x && x.name === name) || null;
}

// boxLoginSave: the token goes to default (one request), or to a named account's store value. The value is only ever in the
// field and the one request body; the field is emptied after every attempt. A refusal shows the server's own words on the
// error line.
async function boxLoginSave(inp, err, btn, o) {
  err.textContent = "";
  btn.disabled = true;
  try {
    const value = inp.value.trim();
    if (!value) { err.textContent = "Paste the token first."; return; }
    await fetchAccounts(); // the list may be older than another tab's claude-box
    let name = boxLoginTarget(o.account, o.forAccount, accountsCache);
    if (name === "default") {
      try {
        await api("/api/accounts/default/token", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ value }) });
      } catch (e) {
        err.textContent = "Saving the token failed: " + e.message;
        return;
      }
    } else {
      name = await boxLoginSaveNamed(name, value, err);
      if (!name) return;
    }
    await fetchAccounts();
    await refreshStore();
    // A box's login on default is read off the profile list (box_claude_credential), not the account list.
    if (name === "default" && typeof refreshProfilesQuiet === "function") await refreshProfilesQuiet();
    if (o.rememberFor) boxLoginRememberWrite(o.rememberFor, name);
    if (typeof o.onSaved === "function") await o.onSaved(name);
  } finally {
    inp.value = "";
    btn.disabled = false;
  }
}

// boxLoginSaveNamed: the token goes to the store under its account's own id, then the account is made or linked (the value
// first, so an account never points at nothing). want "" is the claude-box flow. Returns the account's name, or "" after
// saying why on the error line (or after a dismissed name).
async function boxLoginSaveNamed(want, value, err) {
  let name = want;
  let existing = null;
  if (name) {
    existing = boxLoginFind(name);
    if (!existing) { err.textContent = "Saving the token failed: there is no account named \"" + name + "\"."; return ""; }
  } else {
    name = BOX_LOGIN_ACCOUNT;
    existing = boxLoginFind(name);
    if (existing && !boxLoginShaped(existing)) {
      const asked = await askPrompt({ title: "Name the token account", body: BOX_LOGIN_NAME_BODY, label: "Name", placeholder: "claude-box-2", confirmLabel: "Create" });
      if (asked === null) return "";
      name = asked;
      if (!BOX_LOGIN_NAME_RE.test(name) || name === "default") {
        err.textContent = "That name is not allowed. Use lowercase letters, digits and '-', up to 32 characters.";
        return "";
      }
      existing = boxLoginFind(name);
      if (existing && !boxLoginShaped(existing, name)) {
        err.textContent = "An account named \"" + name + "\" already exists and is set up another way. Pick another name.";
        return "";
      }
    }
  }
  const id = acctTokenId(name);
  try {
    await api("/api/store/values/" + encodeURIComponent(id), { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ value }) });
  } catch (e) {
    err.textContent = "Saving the token failed: " + e.message;
    return "";
  }
  if (!existing) {
    try {
      await api("/api/accounts", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ name, provider: "claude", token_secret: id }) });
    } catch (e) {
      await fetchAccounts();
      err.textContent = "The token is stored, but the account could not be created: " + e.message;
      return "";
    }
  } else if (existing.token_secret !== id) {
    try {
      await api("/api/accounts/" + encodeURIComponent(name), { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(acctPutBody(existing, { token_secret: id })) });
    } catch (e) {
      await fetchAccounts();
      err.textContent = "The token is stored, but it could not be linked to \"" + name + "\": " + e.message;
      return "";
    }
  }
  return name;
}

// boxLoginMount: replaces host's children with the "paste a setup-token" form. opts: account (the account row that gets the
// token) or forAccount (the account the project signs in with), see boxLoginTarget; rememberFor (a profile name: New session
// starts on the account next time), onSaved(name), onCancel().
// With no encrypted store it draws the store form first, and re-mounts the whole component once the store exists, so no store
// line or store error outlives the store.
async function boxLoginMount(host, opts) {
  const o = opts || {};
  if (!(storeState && storeState.initialized)) {
    // The server's own passphrase_mode, so Linux still asks for the passphrase. Without it the form would show the macOS
    // no-passphrase text, so a failed read is an error line instead.
    if (!(await credRefreshView())) {
      const bad = boxLoginEl("div", "ent-err", "Could not read the encrypted store's details. Close this and try again.");
      bad.setAttribute("role", "alert");
      const root = boxLoginGuard(boxLoginEl("div", "boxlogin"));
      root.appendChild(bad);
      host.replaceChildren(root);
      return;
    }
    // onDone re-reads the store first (credRefreshView is what updates storeState), as the other store forms do, so the
    // re-mount sees the store that now exists and goes straight to the paste field.
    const made = async () => { await credRefreshView(); return boxLoginMount(host, o); };
    // Everything the component draws sits in one .boxlogin root: its styles (app.css) are scoped to it, not to the host, so the
    // store form looks the same wherever it opens (the Credentials rules are scoped to Credentials).
    const root = boxLoginGuard(boxLoginEl("div", "boxlogin"));
    root.appendChild(credStoreCreateNode(made, false, BOX_LOGIN_STORE_LEAD, true));
    // The host can step back out (its slot returns to rest), as the paste field's own Cancel does.
    if (typeof o.onCancel === "function") {
      const cancel = boxLoginEl("button", "btn", "Cancel");
      cancel.type = "button";
      cancel.onclick = () => o.onCancel();
      root.appendChild(cancel);
    }
    host.replaceChildren(root);
    return;
  }
  const inp = document.createElement("input");
  inp.type = "password";
  inp.autocomplete = "new-password";
  inp.setAttribute("autocorrect", "off");
  inp.spellcheck = false;
  inp.className = "fld";
  inp.name = "agent-box-box-login-token";
  inp.placeholder = "Paste a setup-token";
  inp.title = "A token printed by claude setup-token";
  inp.setAttribute("aria-label", "Claude setup-token for boxes");
  // A half-pasted token does not stay in a closed dialog's field.
  const dlg = typeof host.closest === "function" ? host.closest("dialog") : null;
  if (dlg) {
    const wipe = () => { inp.value = ""; if (!inp.isConnected) dlg.removeEventListener("close", wipe); };
    dlg.addEventListener("close", wipe);
  }
  const err = boxLoginEl("div", "ent-err");
  err.setAttribute("role", "alert");
  const save = boxLoginEl("button", "btn", "Save token");
  save.type = "button";
  save.onclick = () => boxLoginSave(inp, err, save, o);
  inp.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); save.click(); } };
  const row = boxLoginEl("div", "acct-token");
  row.append(inp, save);
  if (typeof o.onCancel === "function") {
    const cancel = boxLoginEl("button", "btn", "Cancel");
    cancel.type = "button";
    cancel.onclick = () => { inp.value = ""; o.onCancel(); };
    row.appendChild(cancel);
  }
  const box = boxLoginGuard(boxLoginEl("div", "boxlogin"));
  box.append(boxLoginHelpNode(!o.account || o.account === "default"), row, err);
  host.replaceChildren(box);
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { BOX_LOGIN_PROFILE, BOX_LOGIN_ACCOUNT, boxLoginState, boxLoginNextAccount, boxLoginShaped, boxLoginRemember, boxLoginDefaultToken, boxLoginUsesDefaultToken, boxLoginTarget };
}
