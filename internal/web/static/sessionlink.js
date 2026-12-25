"use strict";

// A link to one session: /#session=<id>, what a message on a phone opens (internal/channel, Path). The session opens once the list is loaded
// and the last layout is back, on a phone in the terminal screen. The hash goes from the address bar at once, so a reload opens nothing.
//
// Signed out, the server sends the browser to /login and the browser keeps the hash; login.html puts the id in sessionStorage, and this page
// takes it from there once.
//
// Classic script: every top-level name starts with slink/SLINK_. login.html writes SLINK_KEY by name.

const SLINK_KEY = "culibox:openSession";
const SLINK_TICK_MS = 100;

let slinkWant = "";
let slinkTimer = 0;

// slinkOK: `id` when it can be a session's id (the server's own rule, sessionIDPathRe), else "".
const slinkOK = (id) => (/^[A-Za-z0-9._-]{1,80}$/.test(id) ? id : "");

// slinkId: the session a hash names, or "". The server escapes the id once, so it is read back once.
function slinkId(hash) {
  const m = /^#session=(.+)$/.exec(String(hash || ""));
  if (!m) return "";
  try { return slinkOK(decodeURIComponent(m[1])); } catch (_) { return ""; }
}

// slinkTake: the id this page was opened with, from the hash or from the login page, and both are gone after it.
function slinkTake() {
  const hash = String(location.hash || "");
  if (hash.startsWith("#session=")) history.replaceState(history.state, "", location.pathname + location.search);
  let kept = "";
  try {
    kept = sessionStorage.getItem(SLINK_KEY) || "";
    if (kept) sessionStorage.removeItem(SLINK_KEY);
  } catch (_) { /* storage off: the hash is all there is */ }
  return slinkId(hash) || slinkOK(kept);
}

// slinkReady: the session list was read and the panes of the last visit are back (app.js), so opening one stays.
function slinkReady() {
  return typeof sessionsLoaded !== "undefined" && sessionsLoaded === true && typeof bootRestoreDone !== "undefined" && bootRestoreDone === true;
}

const slinkFind = (id) => (Array.isArray(lastSessions) ? lastSessions : []).find((s) => s && s.id === id);

async function slinkOpen(id) {
  let s = slinkFind(id);
  if (!s) { // it may be newer than the list
    const before = lastSessions;
    try { await refreshSessions(); } catch (_) { /* told below */ }
    s = slinkFind(id);
    if (!s && lastSessions === before) { showToast("CuliBox cannot be reached. Open the link again.", { error: true }); return; }
  }
  if (!s || s.exited) { showToast("That session has ended."); return; }
  // On a phone Settings is a dialog above the terminal, which openTerminal does not close; on the desktop it is a page, which it does.
  if (!(typeof currentPage === "function" && currentPage())) closeDialog("settings-modal");
  openTerminal(id, s.name || id, { agent: true }); // the link is about its agent: not a shell that was left filling the pane
}

function slinkStep() {
  slinkTimer = 0;
  if (!slinkReady()) { slinkTimer = setTimeout(slinkStep, SLINK_TICK_MS); return undefined; }
  const id = slinkWant;
  slinkWant = "";
  return slinkOpen(id);
}

function slinkCheck() {
  const id = slinkTake();
  if (!id) return undefined;
  slinkWant = id;
  return slinkTimer ? undefined : slinkStep();
}

if (typeof window !== "undefined" && typeof location !== "undefined") {
  window.addEventListener("hashchange", slinkCheck);
  slinkCheck();
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { SLINK_KEY, slinkId };
}
