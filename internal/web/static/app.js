"use strict";

// --- static chrome glyphs ----------------------------------------------------------------------------------
// index.html holds an empty <svg data-uicon="name"> where a chrome glyph goes (#168); this fills them, first of all: it
// REPLACES each node, so anything bound to or fetched from one earlier would be lost. Every id these sit in is on the
// <button> around the svg, which stays; the scripts that run before this one touch only those buttons.
if (typeof document !== "undefined" && typeof paintStaticIcons === "function") paintStaticIcons(document);

// --- fetch helpers -----------------------------------------------------------
// api(path, opts) is fetch + the error shape below. opts.timeoutMs (session actions: deadline.js ACTION_*_MS) bounds the
// whole call, body included: past it the request is aborted and the call rejects with actionTimeoutError (`timedOut`, no
// status), which toastFailText words as the standard "Could not <what>." with the raw text behind Copy details.
function api(path, opts) {
  if (!opts || !opts.timeoutMs) return apiRun(path, opts);
  const ms = opts.timeoutMs;
  const rest = Object.assign({}, opts);
  delete rest.timeoutMs;
  return withDeadline(ms, (signal) => apiRun(path, Object.assign(rest, { signal })));
}
async function apiRun(path, opts) {
  const res = await fetch(path, opts);
  if (res.status === 401) sysNoteSignedOut(); // any call: the login is gone (Plan 7, R5)
  if (!res.ok) {
    let msg = res.statusText;
    let code = "";
    let body = null;
    try { body = await res.json(); msg = body.error || msg; code = body.code || ""; } catch (_) {}
    const err = new Error(msg);
    // The parsed body and Retry-After ride along for callers that need more
    // than the sentence (a 409 that names who uses an entry, a 429's wait).
    err.body = body;
    err.retryAfter = res.headers ? res.headers.get("Retry-After") || "" : "";
    // The status and machine code ride along so a caller can act on a specific
    // refusal (a locked store, 423) instead of parsing prose.
    err.status = res.status;
    err.code = code;
    throw err;
  }
  return res.status === 204 ? null : res.json();
}

const $ = (id) => document.getElementById(id);
const enc = new TextEncoder();

// copyText copies to the clipboard and reports whether it actually worked via
// done(ok). The app is served over HTTP (not a secure context), so
// navigator.clipboard is usually unavailable: fall back to a hidden off-screen
// textarea + execCommand("copy"), which works over plain HTTP but can itself
// fail — its return value is what ok reports in that branch. `done` also
// restores terminal focus (the textarea steals it). window.__lastCopied is a
// test hook.
function copyText(text, done) {
  window.__lastCopied = text;
  const finish = (ok) => { if (done) done(ok); };
  if (window.isSecureContext && navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(() => finish(true), () => finish(execCopy(text)));
    return;
  }
  finish(execCopy(text));
}
// execCopy returns whether execCommand("copy") actually succeeded: it can
// return false, or throw, with no other observable symptom.
function execCopy(text) {
  const ta = document.createElement("textarea");
  ta.value = text;
  ta.style.position = "fixed"; ta.style.top = "0"; ta.style.left = "0"; ta.style.opacity = "0";
  // document.body is inert while a showModal() dialog is open, so focus() and
  // select() silently fail there and the copy with them. Host the textarea in
  // the topmost open dialog (the last one in document order) when there is one.
  const open = document.querySelectorAll("dialog[open]");
  const host = open.length ? open[open.length - 1] : document.body;
  host.appendChild(ta);
  ta.focus(); ta.select();
  let ok = false;
  try { ok = document.execCommand("copy"); } catch (_) { /* best effort */ }
  host.removeChild(ta);
  return ok;
}

// PROBE_MS bounds every request on the reconnect path. A page whose fetches are
// wedged (e.g. behind an unanswered basic-auth challenge) leaves promises pending
// forever; without a deadline that silently killed the reconnect loop.
const PROBE_MS = 4000;

// timedFetch is fetch with a hard deadline (see deadlineSignal).
function timedFetch(path, ms) {
  return fetch(path, { signal: deadlineSignal(ms) });
}

// sessionRecord asks the server once for this session's state (sessionConn, activity.js). status is "live" |
// "exited" | "detached", null if it is no longer listed (gone), or "unknown" when the server could not be asked.
// "unknown" must NOT be confused with null: only a definite "this session is not listed" may end a terminal.
// restartBlocked: the server refuses this session's Restart because it is a stopped shell whose parent is stopped
// too (restart_blocked); it comes back with its parent, so the ended bar must not offer Restart. It comes from the
// same fresh list as the status.
async function sessionRecord(id) {
  try {
    const res = await timedFetch("/api/sessions", PROBE_MS);
    if (!res.ok) return { status: "unknown", restartBlocked: false };
    const list = await res.json();
    return sessionConn((list || []).find((x) => x.id === id));
  } catch (_) {
    return { status: "unknown", restartBlocked: false };
  }
}

// reattachSession asks the server to attach a detached session's terminal again, once (#484). It answers when the attempt
// is over (up to about 5 s) and never rejects:
//   "attached"      it works (also when it already did)
//   "ended"/"gone"  the agent has ended / the session is not listed
//   "failed"        it did not work; the agent still runs
//   "unauthorized"  signed out (api() has told the page)
//   "unreachable"   no answer from CuliBox: a network failure, the deadline, or a proxy's own 502/503/504. Nothing is
//                   known about the agent then.
const REATTACH_MS = 10000;
async function reattachSession(id) {
  try {
    await api("/api/sessions/" + encodeURIComponent(id) + "/reattach", { method: "POST", timeoutMs: REATTACH_MS });
    return "attached";
  } catch (e) {
    const st = e && e.status;
    if (!st || st === 502 || st === 504 || (st === 503 && e.code !== "reattach_failed")) return "unreachable";
    if (st === 401) return "unauthorized";
    if (st === 404) return "gone";
    return st === 409 && e.code === "ended" ? "ended" : "failed";
  }
}

// probeServer classifies why we cannot reach the socket: "ok" (server answered),
// "unauthorized" (the login/cookie is stale: a reload is the cure), "unreachable"
// (down, or this page's requests are wedged). A successful probe also re-mints the
// WS cookie server-side, so a stale-cookie tab heals itself here.
async function probeServer() {
  try {
    const res = await timedFetch("/api/meta", PROBE_MS);
    if (res.status === 401 || res.status === 403) return "unauthorized";
    return res.ok ? "ok" : "unreachable";
  } catch (_) {
    return "unreachable";
  }
}

// Grid + tabs live in tabs.js; terminals in terminal-tab.js; viewers in
// viewer-tab.js; the file tree in filetree.js. This file owns boot and the
// sidebar (spawn form, profile editor, session list).

// Sidebar toggle: fully hide the sidebar so the terminal fills the width. State
// persists across reloads (applied pre-paint by the inline <head> script).
// Named so the command palette can invoke the same path as the ☰ button rather
// than duplicating it (or synthesising a click on the DOM node).
function toggleSidebar() {
  // No sidebar to toggle below the breakpoint (the bottom nav picks the
  // screen), and a value stored here would silently flip the next wide window.
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
  // Each state shows exactly one toggle (the sidebar's «, the rail's » without), so
  // the one just pressed disappears: hand focus to the other.
  const rail = $("rail48");
  const active = document.activeElement;
  const railToggle = rail && rail.querySelector(".ri.tog"); // by class: the » is not the only .ri
  const fromToggle = !!active && (active === $("sidebar-toggle") || active === $("side-collapse") || (!!rail && active === railToggle));
  const hidden = document.documentElement.classList.toggle("sidebar-hidden");
  try { localStorage.setItem("sidebarHidden", hidden ? "1" : "0"); } catch (_) {}
  // Shown again: the splitter's aria-valuenow reads the drawn width (a page loaded hidden never had one).
  if (!hidden && typeof syncSplitterAria === "function") syncSplitterAria();
  if (typeof noticeMenuClose === "function") noticeMenuClose(false); // it hangs on <body>, its row is going
  renderGrid(); // reflow/refit terminals to the new width
  renderRail48(); // the rail has just appeared or gone
  if (fromToggle) {
    const next = hidden ? rail && rail.querySelector(".ri.tog") : $("side-collapse");
    if (next) next.focus();
  }
}
$("sidebar-toggle").onclick = toggleSidebar;
$("side-collapse").onclick = toggleSidebar;
$("steer-toggle").onclick = toggleSteerRail;

// --- desktop Files dock (spec 5.3/5.4) -----------------------------------------
// One dock, a column right of the pane grid (desktop.css: the panes shrink for
// it, nothing is covered), showing the file tree (Files). Its width is
// positionDrawer's (dockfit.js). The tree is the EXISTING #files-pane node,
// moved in on first use (a DOM move, not a copy: every listener and the tree's
// state travel with it) and put back exactly where it was when the viewport
// crosses into mobile, whose Files screen expects #files-pane inside #sidebar.
// drawerFor (deskshell.js) owns the toggle decision. Activity and Access are
// not drawers: they are views in the pane body (tabs.js Cell.setView), and the
// steer rail stays hidden in #layout on desktop.
//
// Declared up here, before boot builds the first cells: tabs.js reads it while
// painting a header, and a `let` read before its line throws.
// pinned: the dock stays on sessionId while focus moves (dockFollow, docktabs.js).
let drawerState = { open: null, sessionId: null, pinned: false };
// The explorer opened for the moment (dockfit.js treeOpen; Go to file, Reveal in tree, or
// the strip where the window cannot hold it): the fold it was asked at ("folded" or "full"), else null. It is spent when the fold changes, when
// the strip is pressed again, on Esc, and when a file is opened from the column.
let dockTreeAsk = null;
// Full mode over a jump: the session the dock was last drawn in Full for, and the one whose Full a session with no file open took off
// (paintDrawerLayout): it is back with that session. Null for none; closing the dock and any press on Full / Exit full forget it.
let dockFullAt = null;
let dockFullLeft = null;
// The session Full mode was on for before the one it is on for now: both hold a file, so a jump left it standing (dockUncover).
let dockFullFrom = null;
let dockLingerTimer = 0; // the fold due after a file opened from the tree (dockOpenFromTree)
// What the last positionDrawer drew: the fold the strip is at without an ask (the
// key dockTreeAsk is compared with), the pane area's width and the dock's and
// explorer's, so a key press steps from what is on screen.
let dockDrawn = { fold: "", avail: 0, dockW: 0, treeW: 0 };
// The key of the empty state the grid shows now ("" when it shows panes), so a
// poll repaints it only when what it says changed. Declared up here for the
// same reason as drawerState: renderGrid reads it while boot builds the cells.
let emptyShownKey = "";
// The boot restore has run (or given up): until then the grid may be about to
// get its tabs back, so the empty state stays silent instead of flashing.
let bootRestoreDone = false;
// node -> { parent, next }: where a moved node came from. Filled on the first
// move only, emptied by restoreDrawerNodes.
const drawerOrigins = new Map();

function drawerDesktop() {
  return !(typeof mobileActive === "function" && mobileActive(window.innerWidth));
}

// toggleDrawer: a header tab's press. Opens `kind` for the session, closes it if
// that is what is already showing, or switches.
function toggleDrawer(kind, sessionId) {
  if (!drawerDesktop()) return;
  // A drawer hangs over the panes, which a page hides: close it first, or leave things as they are if it is kept.
  if (closePageHolds(() => toggleDrawer(kind, sessionId))) return;
  applyDrawer(drawerFor(drawerState, kind, sessionId == null ? null : sessionId));
}

// openDrawer: show `kind` for the session whatever is showing now (menu items,
// a press that also moved focus). opts.explicitRoot: an explicit
// "show me this session's files" (the menu's Open files here), which re-roots
// the tree even if it already follows the session; see drawerRootTree.
function openDrawer(kind, sessionId, opts) {
  if (!drawerDesktop()) return;
  if (closePageHolds(() => openDrawer(kind, sessionId, opts))) return;
  applyDrawer({ open: kind, sessionId: sessionId == null ? null : sessionId }, opts);
}

// revealInTree shows a viewer's file in the tree: the Files dock on desktop
// (the viewer's own session: the dock's for a dock viewer, the pane's
// terminal for a pane viewer, none otherwise), the Files screen on mobile. Then
// ftReveal expands down to the row. false (with a toast) when it cannot.
async function revealInTree(viewer) {
  const can = revealable(viewer);
  if (!can.ok) { showToast(can.title, { error: true }); return false; }
  if (mobileActive(window.innerWidth)) {
    setMobileScreen("files");
  } else {
    let sid = null;
    if (dockHasViewer(viewer)) sid = drawerState.sessionId;
    else {
      const cell = cells.find((c) => c.tabs.includes(viewer));
      const t = cell ? cellTerminal(cell) : null;
      sid = t ? t.id : null;
    }
    openDrawer("files", sid);
    dockTreeReveal(); // a folded explorer cannot show the row: open its column
  }
  const ok = await ftReveal(viewer.path);
  if (!ok) showToast("Could not show that file in the tree", { error: true });
  return ok;
}

// closeDrawerFor: close the drawer if it is showing `kind` (any, if undefined)
// for `sessionId` (any, if undefined).
function closeDrawerFor(sessionId, kind) {
  if (!drawerState.open) return;
  if (sessionId !== undefined && drawerState.sessionId !== sessionId) return;
  if (kind !== undefined && drawerState.open !== kind) return;
  applyDrawer({ open: null, sessionId: drawerState.sessionId });
}

// headerDrawerPress: a Files press in a pane header. A mouse press on a
// pane that was not focused has already moved focus there, and with it an open
// drawer (drawerFollowFocus), so toggling would close what the user just asked
// to see: open instead. A keyboard press moves no focus (e.detail is 0).
function headerDrawerPress(cell, kind, sessionId, e) {
  if (e && e.detail > 0 && !cell._pressFocused) { openDrawer(kind, sessionId); return; }
  // A keyboard press on an unfocused pane: focus it first, so the drawer hangs
  // under this pane's header. That focus change runs drawerFollowFocus, which
  // already moves an open drawer to this pane's session, so a toggle would
  // close it: open, the same rule as the mouse press above.
  if (focusedCell !== cell) { setFocusedCell(cell); openDrawer(kind, sessionId); return; }
  toggleDrawer(kind, sessionId);
}

function moveIntoDrawer(node, body) {
  if (!node || node.parentElement === body) return;
  if (!drawerOrigins.has(node)) drawerOrigins.set(node, { parent: node.parentElement, next: node.nextSibling });
  body.appendChild(node);
}

function applyDrawer(next, opts) {
  const dr = $("drawer");
  const body = $("drawer-body");
  if (!dr || !body) return;
  // A dirty buffer in the Files drawer's viewer asks before anything takes it
  // away (closing, another session); Cancel leaves the drawer as it is.
  // The ask is async, so this call ends here and a confirmed one comes back in.
  // The dock put aside (drawerAside) discards nothing: its viewers stay whole, so nothing is asked.
  const aside = !!(opts && opts.aside);
  if (!aside && !(opts && opts.discardOk) && typeof drawerWouldDiscard === "function" && drawerWouldDiscard(drawerState, next)) {
    drawerConfirmLeave().then((ok) => {
      if (!ok) return;
      drawerDiscard();
      applyDrawer(next, Object.assign({}, opts, { discardOk: true }));
    });
    return;
  }
  const prev = drawerState;
  // The pin belongs to the dock showing one session: it carries over while that session stays open, and an explicit
  // press for another session or a close ends it. A caller that says (the pin's own toggle) is believed.
  const keepPin = !!(next.open && prev.open && prev.pinned && next.sessionId === prev.sessionId);
  next = { open: next.open, sessionId: next.sessionId, pinned: next.pinned === undefined ? keepPin : !!next.pinned && !!next.open };
  drawerState = next;
  if (next.open) drawerHeld = null;
  // Opened, by hand or by Restore: whatever a maximize still meant to bring back is on screen now (tabs.js).
  if (next.open && typeof maxFilesTaken === "function") maxFilesTaken();
  // The explorer is the right column of the Files body; the viewer column beside it
  // is filesdrawer.js's.
  if (next.open === "files") moveIntoDrawer($("files-pane"), $("drawer-tree") || body);
  dr.dataset.kind = next.open || "";
  dr.hidden = !next.open;
  if (!next.open) {
    paintDrawerMax(false, false); // Full mode lasts one opening: it hides the panes
    dockFullLeft = null;
    dockFullFrom = null;
    dockTreeAsk = null; // and so does the explorer opened from the strip
  }
  paintDrawerHead();
  positionDrawer();
  if (next.open === "files") drawerRootTree(next.sessionId, !!(opts && opts.explicitRoot));
  if (typeof drawerFilesApply === "function") drawerFilesApply(prev, next, aside);
  for (const c of cells) paintDrawerTabs(c);
  dockRefit(); // the grid gained or lost the dock's width
  // What the caller wanted done once the dock is there (filesdrawer.js dockOpenFile: show a file). It rides in opts through
  // every held path above (a discard ask, a page that had to close), so it runs when the open really happened, and never
  // when the user said Cancel.
  if (opts && typeof opts.after === "function") opts.after();
}

// drawerAside: a pane, or half of one, is being maximized (tabs.js): Files goes out of the way, hidden and not closed. Every
// viewer stays alive with its edits, and nothing is asked. Returns what was open, for drawerBack: {sid, pinned}, or null. `off`: it goes
// because this session comes to the front, not for the one in front now: {full} says which one was left in Full mode, for its return.
function drawerAside(off) {
  if (!drawerDesktop()) return null;
  if (!drawerState.open) { // or still waiting to come back (drawerBack): this maximize takes it over
    const held = drawerHeld;
    drawerHeld = null;
    if (held && held !== true && off) held.off = off;
    return held;
  }
  const was = { sid: drawerState.sessionId, pinned: !!drawerState.pinned };
  if (off) Object.assign(was, { off, full: dockFullAt || dockFullLeft });
  applyDrawer({ open: null, sessionId: was.sid }, { aside: true });
  return was;
}

// drawerBack: Restore brings Files back as drawerAside left it; `files` is what that returned, or true after a reload, when
// only "it was open" is known. It opens on the focused pane's session, as an unpinned dock follows focus anyway, except where
// it was pinned to a live session or holds unsaved edits: then on its own, and the usual follow (syncFocusedTree) asks about the edits
// when focus is elsewhere. A window that has become too narrow for it keeps its terminals, as after a reload (dockForcesFull).
// While it cannot be placed (that, a page over the panes, or a phone-wide window) it is held for drawerBackLate. `went`: the person has
// gone to the session in front, by its row or its tab. One that Files did not go away for has it as they left it, over the panes too,
// unless a session in a pane waits for an answer. Files comes back over any other session too when the one with the unsaved edits is in
// no pane any more (`gone`): nothing else would show them again, and the question about them.
let drawerHeld = null;
function drawerBack(files, went) {
  if (!files || drawerState.open) return;
  if (!drawerDesktop() || !dockMeasure()) { drawerHeld = files; dockKeepOpen(); return; }
  const was = files === true ? { sid: null, pinned: false } : files;
  const here = (cellTerminal(focusedCell) || {}).id || null;
  const pinned = !!(was.pinned && drawerLiveSids().includes(was.sid));
  const edits = was.sid !== null && drawerHasUnsaved();
  const sid = pinned || edits || !here ? was.sid : here;
  const gone = edits && !pinned && sid !== here && !paneHasTab(sid);
  const over = went && (gone || (was.off && was.off !== here && sid === here)) && !tabWaits(cellTerminal(focusedCell)) && !hidesPrompt(focusedCell);
  if (!over && dockForcesFull(sid)) { drawerHeld = files; return; } // not over the terminals: when there is room (drawerBackLate)
  if (was.full) dockFullLeft = was.full;
  applyDrawer({ open: "files", sessionId: sid, pinned });
  if (sid !== here) syncFocusedTree(); else dockTakeKeys();
}

// drawerRefTook: `f` is what drawerAside returned (null, or true after a reload); a session it names goes on as `to`.
function drawerRefTook(f, from, to) {
  if (!f || f === true) return;
  for (const k of ["sid", "full", "off"]) if (f[k] === from) f[k] = to || null;
}

// drawerTook: session `from` goes on as `to` (sessionseat.js): the dock that shows it, its Full mode, and the reply being typed to it.
function drawerTook(from, to) {
  if (drawerState.sessionId === from) drawerState = { open: drawerState.open, sessionId: to || null, pinned: !!to && !!drawerState.pinned };
  drawerRefTook(drawerHeld, from, to);
  if (dockFullAt === from) dockFullAt = to || null;
  if (dockFullLeft === from) dockFullLeft = to || null;
  if (dockFullFrom === from) dockFullFrom = to || null;
  seatMoveMap(replyDrafts, from, to);
}

// drawerHold: Files stays out of the way until drawerBackLate, or until something is maximized over it, which takes it over
// (drawerAside). `files`: what a maximize that has just ended had hidden; null: Files as it is now. `off`: drawerAside's.
function drawerHold(files, off) {
  drawerHeld = files || drawerAside(off) || drawerHeld; // drawerAside: null on a phone, which holds what the desktop left
}

// drawerBackLate: the page closed, the window changed size or another session was opened: a held dock comes back if there is room now,
// unless something is maximized again (which then holds it: drawerAside), or it has unsaved edits of a session that is in a pane but not
// in front: nobody asked to leave those, so it waits for that session instead of asking. `went`: drawerBack's.
function drawerBackLate(went) {
  if (!drawerHeld || currentMaximized()) return;
  const { sid, pinned } = drawerHeld, here = cellTerminal(focusedCell);
  if (sid && !pinned && here && here.id !== sid && drawerHasUnsaved() && paneHasTab(sid)) return;
  drawerBack(drawerHeld, went);
}

// drawerRootTree roots the tree at the drawer's session. A header tab press
// uses its terminal's cwd under the same follow-key syncFocusedTree uses (so a
// tree already following it does not reload). `explicit` (the menu's Open
// files here) passes NO key, like the mobile path: an explicit request must
// re-root even when the key says the tree already follows this session (a
// manual root change since then leaves the key in place), and no key also
// clears the guard, so the tree resumes following focus at the next change.
// Without a usable terminal cwd: the session's recorded cwd; with no session,
// whatever the focused tab resolves to. The terminal's root and key come from
// treeFollowTarget, so an agent inside a git worktree roots the tree at that
// worktree, both here and in syncFocusedTree (#49).
function drawerRootTree(sessionId, explicit) {
  const t = sessionId ? terminalTabFor(sessionId) : null;
  const s = sessionId ? (lastSessions || []).find((x) => x.id === sessionId) : null;
  const live = t ? treeFollowTarget(t) : null; // null: not rootable (outside $HOME) or unresolved
  // A cwd /api/fs/list refuses (outside $HOME) is never a root: the tree would
  // be replaced by one "forbidden" line, and the mobile Files screen shares it.
  // Such a session leaves the tree where it is, the same as syncFocusedTree.
  // treeCwd: the record's cwd, or its resolved spelling when only that is a root.
  const rec = s ? treeCwd(s.cwd, undefined, s.cwd_resolved) : "";
  if (explicit) {
    const cwd = (live && live.root) || rec;
    if (cwd && rootableCwd(cwd)) {
      syncTreeToRoot(cwd).catch(() => {});
      if (live && typeof ftForgetLeft === "function") ftForgetLeft(live.key); // not a root picked by hand before
      return;
    }
  }
  if (live) { syncTreeToRoot(live.root, live.key).catch(() => {}); return; }
  if (rec) { syncTreeToRoot(rec).catch(() => {}); return; }
  syncFocusedTree();
}

// dockTreeResync: what decides the tree's root changed while focus did not (a tab learned its session's folder, the list of
// workspace roots changed): root the tree at the dock's own session, pinned or not, else at the focused tab. A root picked by
// hand still holds: the follow key is the same.
function dockTreeResync() {
  if (drawerState.open === "files" && drawerState.sessionId && drawerDesktop()) drawerRootTree(drawerState.sessionId);
  else syncFocusedTree();
}

function drawerSessionName(id) {
  if (!id) return "";
  const s = (lastSessions || []).find((x) => x.id === id);
  if (s) return s.name || s.id;
  const t = terminalTabFor(id);
  return t ? t.title() : id;
}

// paintDrawerHead: FILES, then (with 2+ panes, where more than one session is on screen) the session the dock shows, what
// it does with focus, and the pin. With one pane there is nothing to follow or pin, so those three are not drawn.
function paintDrawerHead() {
  const title = $("drawer-title");
  const sess = $("drawer-sess");
  if (!title || !sess) return;
  title.textContent = "Files";
  const sid = drawerState.sessionId;
  const n = drawerSessionName(sid);
  const multi = gridCols() > 1;
  const rec = sid ? (lastSessions || []).find((x) => x.id === sid) : null;
  const dot = $("drawer-sess-dot");
  if (dot) dot.className = rec && typeof deskDot === "function" ? deskDot(rec).cls : "dot";
  const nameEl = $("drawer-sess-name");
  if (nameEl) nameEl.textContent = n;
  sess.title = n;
  sess.hidden = !multi || !n;
  const pinned = !!drawerState.pinned;
  const hint = $("drawer-hint");
  if (hint) {
    hint.textContent = pinned ? "pinned" : "follows the focused pane";
    hint.hidden = !multi;
  }
  const pin = $("drawer-pin");
  if (pin) {
    pin.hidden = !multi;
    pin.disabled = !sid;
    pin.setAttribute("aria-pressed", pinned ? "true" : "false");
    pin.title = pinned ? "Unpin: let the dock follow the focused pane" : "Keep the dock on " + (n || "this session");
    pin.setAttribute("aria-label", pinned ? "Unpin the dock" : "Pin the dock to " + (n || "this session"));
  }
}

// toggleDrawerPin: the header's pin. Pinned, the dock stays on its session while focus moves (dockFollow), and so does
// its tree. Unpinning lets both follow focus again at once, through the same dirty-buffer gate as any focus move:
// syncFocusedTree re-roots the tree (drawerFilesApply, which moves the header and the viewer, does not) and then runs
// drawerFollowFocus.
function toggleDrawerPin() {
  if (!drawerState.open || !drawerDesktop() || !drawerState.sessionId) return;
  drawerState = { open: drawerState.open, sessionId: drawerState.sessionId, pinned: !drawerState.pinned };
  paintDrawerHead();
  if (!drawerState.pinned) syncFocusedTree();
}

// paintDrawerTabs: the pressed state of a pane's Files control follows the drawer:
// the toggle button of a terminal pane, or the one Files tab of a pane of files (the
// only header controls with data-k; Activity/Access are views, Cell.setView). Only
// aria-pressed moves, which is also what draws it (desktop.css): the kit's one pressed
// look, never a second selected tab. Never a rebuild: see drawerFollowFocus.
function paintDrawerTabs(cell) {
  if (!cell || !cell.bar) return;
  const term = cellTerminal(cell);
  const sid = term ? term.id : null;
  // A pane of files has no session; its tab is the drawer's only while it is
  // the focused one.
  const mine = drawerState.sessionId === sid && (sid !== null || cell === focusedCell);
  for (const b of cell.bar.querySelectorAll("[data-k]")) {
    const on = mine && drawerState.open === b.dataset.k;
    b.setAttribute("aria-pressed", on ? "true" : "false");
  }
}

// drawerLiveSids: the sessions that can still be shown (the list, minus the ended ones), for dockFollow's pin check.
function drawerLiveSids() {
  return (lastSessions || []).filter((s) => !s.exited).map((s) => s.id);
}

// drawerPinCheck: the session list changed. A pinned session that has ended no longer holds the dock, so the dock and
// its tree follow focus again. syncFocusedTree, not drawerFollowFocus alone: the tree stayed on the pinned session
// (drawerKeepsTree) and only syncFocusedTree re-roots it; it ends in drawerFollowFocus. A pin on a live session, or no
// pin, is left alone (no work per poll).
function drawerPinCheck() {
  if (!drawerState.pinned || drawerLiveSids().includes(drawerState.sessionId)) return;
  syncFocusedTree();
}

// drawerGoneCheck: the session list changed. A dock whose session the list no longer names (End session, or its kept
// row expired) follows the focused pane's listed session, else closes, as a reload would show it; an unsaved edit holds
// it open (drawerGoneStep, drawerfiles.js). Follow goes through syncFocusedTree for drawerPinCheck's reason. A listed
// session, ended or not, keeps its dock, and a closed dock costs nothing per poll.
function drawerGoneCheck() {
  if (!drawerState.open || !drawerState.sessionId) return;
  const term = cellTerminal(focusedCell);
  const step = drawerGoneStep(drawerState, lastSessions, term ? term.id : null, typeof drawerHasUnsaved === "function" && drawerHasUnsaved());
  if (step === "follow") syncFocusedTree();
  else if (step === "close") closeDrawerFor(drawerState.sessionId);
}

// drawerFollowFocus: the dock's tree already follows the focused tab
// (syncFocusedTree), so its session and its header do too, unless the dock is
// pinned to a live session. dockFollow (docktabs.js) decides: a pin on a session
// that has ended is dropped here, and a focused pane with no session leaves the
// dock on the last session it showed.
function drawerFollowFocus() {
  if (!drawerState.open || !drawerDesktop()) return;
  const term = cellTerminal(focusedCell);
  const f = dockFollow({ sid: drawerState.sessionId, pinned: !!drawerState.pinned }, term ? term.id : null, drawerLiveSids());
  if (f.sid !== drawerState.sessionId) {
    const next = { open: drawerState.open, sessionId: f.sid, pinned: f.pinned };
    if (term && f.sid === term.id && tabWaits(term) && dockGiveWay(f.sid)) return;
    // A dirty buffer in the Files viewer asks first (once: a Cancel is kept
    // until focus comes back or the buffer changes). Cancel keeps the drawer,
    // and its tree (drawerKeepsTree), on its session; Discard follows focus.
    if (typeof drawerHoldOnFollow === "function" && drawerHoldOnFollow(next)) {
      positionDrawer();
      dockTakeKeys(); // over the panes it keeps the keyboard too
      return;
    }
    const prev = drawerState;
    drawerState = next;
    paintDrawerHead();
    for (const c of cells) paintDrawerTabs(c);
    if (typeof drawerFilesApply === "function") drawerFilesApply(prev, next);
    if (term && f.sid === term.id && tabWaits(term)) { // Full mode that came along, or came back, or that this window forces
      positionDrawer();
      dockUncover(f.sid);
    }
  } else {
    if (f.pinned !== !!drawerState.pinned) { // the pinned session ended while it was the focused one
      drawerState = { open: drawerState.open, sessionId: drawerState.sessionId, pinned: f.pinned };
      paintDrawerHead();
    }
    if (typeof drawerFocusSame === "function") drawerFocusSame();
  }
  positionDrawer();
  dockTakeKeys();
}

// drawerTabClosed: a tab was closed. If it was the drawer's session's last tab,
// the drawer moves to whatever the focused pane shows.
function drawerTabClosed(id) {
  if (!drawerState.open || drawerState.sessionId !== id || !id || terminalTabFor(id)) return;
  drawerFollowFocus();
}

// dockCols: the pane columns dockLayout counts (dockfit.js): two for cols-2|3|4, one for a single pane. A maximized pane
// leaves one column on screen whatever the cell count is.
function dockCols() {
  return currentMaximized() || gridCols() < 2 ? 1 : 2;
}

// dockTreeShare: the explorer's stored share, or null for the dock's default. drawersize.js normalises "never dragged"
// to its own TREE_DEFAULT (.4, the old drawer's), which is not the dock's (.35): that value means "the default" here, and
// a double-click on the splitter (it stores TREE_DEFAULT) puts the default back.
function dockTreeShare() {
  return drawerSize.tree === TREE_DEFAULT ? null : drawerSize.tree;
}

// dockMeasure: the width the panes and the dock divide (the grid's left edge to the layout's right edge, whether the
// dock sits in the flow beside the panes or, in Full mode, over them) and where that starts. null while a page hides
// the grid: pageClosed measures again.
function dockMeasure() {
  const lay = $("layout");
  const grid = $("grid");
  if (!lay || !grid) return null;
  const lr = lay.getBoundingClientRect();
  const gr = grid.getBoundingClientRect();
  // Not drawn, rather than 0 px wide: a window narrowed in one step leaves a wide dock and no grid at all, and that is
  // exactly when the dock has to give the room back.
  if (!(gr.width > 0) && grid.getClientRects().length === 0) return null;
  return { avail: Math.floor(lr.right - gr.left), left: gr.left };
}

// paintDrawerLayout: the dock's geometry for `avail`. dockLayout decides the widths: the dock, the explorer column or its
// folded strip, and whether the panes can keep their floors at all. When they cannot, the dock opens in Full mode over
// them (data-forced: the same overlay as Full, so no terminal is resized to nothing) and dockFullLayout divides the pane
// area. Forced Full mode lasts only while it is needed: the pushed dock comes back when there is room, and a Full
// pressed before that does not survive it. `over` = {dockShare?, explorerPx?, treePx?, explorer?} is a drag in progress, not yet stored.
// With no file open (dockTreeOnly) the dock is only the tree: data-only drops the editor column, dockTreeLayout sizes it, and
// it is never in Full mode.
function paintDrawerLayout(avail, over) {
  const dr = $("drawer");
  const body = $("drawer-body");
  if (!dr || !body) return;
  const o = over || {};
  const dockShare = o.dockShare !== undefined ? o.dockShare : drawerSize.width;
  const treeShare = dockTreeShare();
  const explorerPx = o.explorerPx !== undefined ? o.explorerPx : drawerSize.explorerPx;
  const treePx = o.treePx !== undefined ? o.treePx : drawerSize.only;
  const explorer = o.explorer !== undefined ? o.explorer : drawerSize.explorer;
  const only = dockTreeOnly(drawerState.sessionId);
  const sid = drawerState.sessionId;
  if (!only && sid && dockFullLeft === sid) {
    dockFullLeft = null; // used up either way
    if (dr.dataset.max !== "1" && !hidesPrompt(focusedCell)) paintDrawerMax(true, false);
  }
  if (only) dr.dataset.only = "1";
  else delete dr.dataset.only;
  const plan = (treeOpen) => only ? dockTreeLayout({ avail, cols: dockCols(), treePx, treeOpen })
    : dockLayout({ avail, cols: dockCols(), dockShare, treeShare, explorerPx, treePx, explorer, treeOpen });
  const base = plan(false);
  // What the strip is at, apart from any ask: a resize that changes it spends an explorer opened from the strip.
  const fold = base.full ? "full" : base.treeFolded ? "folded" : "open";
  if (dockTreeAsk !== null && dockTreeAsk !== fold) dockTreeAsk = null;
  const open = dockTreeAsk !== null;
  // With no file open the explorer is the whole dock, and its fold control is drawn only for the strip's transient open
  // (desktop.css). Esc folds only that one, so only then the control names the key.
  const foldBtn = $("drawer-tree-fold");
  if (foldBtn) foldBtn.title = open ? "Fold the explorer (Esc)" : "Fold the explorer";
  if (open) dr.dataset.treeOpen = "1";
  else delete dr.dataset.treeOpen;
  const lay = open ? plan(true) : base;
  if (lay.full) {
    if (dr.dataset.forced !== "1") paintDrawerMax(true, true);
  } else if (dr.dataset.forced === "1" || (only && dr.dataset.max === "1")) {
    if (dr.dataset.forced !== "1" && dockFullAt !== sid) dockFullLeft = dockFullAt; // a jump, not its last file closing
    paintDrawerMax(false, false);
  }
  const full = dr.dataset.max === "1";
  if (full && dockFullAt && dockFullAt !== sid) dockFullFrom = dockFullAt;
  dockFullAt = full && dr.dataset.forced !== "1" ? sid : null;
  const parts = full ? dockFullLayout({ width: avail, treeShare, explorerPx, explorer, treeOpen: open }) : lay;
  dr.style.setProperty("--grid-w", avail + "px");
  if (!lay.full) {
    dr.style.setProperty("--dock-w", lay.dockW + "px");
    // The grid beside the dock reserves this width while Full is on and not forced (desktop.css), and a custom property only
    // reaches descendants: their shared parent carries it too.
    const host = $("layout");
    if (host) host.style.setProperty("--dock-w", lay.dockW + "px");
  }
  body.style.setProperty("--dr-tree", parts.treeW + "px");
  if (parts.treeFolded) dr.dataset.folded = "1";
  else delete dr.dataset.folded;
  dockDrawn = { fold, avail, dockW: full ? avail : lay.dockW, treeW: parts.treeW };
  // An explorer that unfolds (or opens from the strip) shows the open file it could not show folded (dockreveal.js).
  if (typeof dockRevealSync === "function") dockRevealSync();
}

// dockForcesFull: would the dock, opened now for session `sid`, land in forced Full mode (dockLayout full)? What the first paint of an open
// dock would decide, asked before opening: the pane area is measured with the dock closed, which is the same width the open
// dock divides. A grid that cannot be measured (a page hides it) is a yes: not knowing is not a reason to cover the terminals.
function dockForcesFull(sid) {
  const m = dockMeasure();
  if (!m) return true;
  if (dockTreeOnly(sid)) return false; // only the tree: it folds, it never covers the panes
  return dockLayout({ avail: m.avail, cols: dockCols(), dockShare: drawerSize.width, treeShare: dockTreeShare(), treePx: drawerSize.only, treeOpen: false }).full;
}

// positionDrawer: sizes the dock. It is a column beside the pane grid (desktop.css), so nothing is hung under a pane's
// header any more and nothing covers a strip or banner; the grid's px are what the widths come from.
function positionDrawer() {
  if (typeof toastPlace === "function") toastPlace(); // the toast stack clears the same strips (Plan 7 call 10)
  const dr = $("drawer");
  if (!dr || dr.hidden || !drawerDesktop()) return;
  // Not during a drag of the dock's edge or splitter: the drag lays the dock out (wireDrawerSplit), and the stored width would
  // take its place whenever the pointer rests. The release lays out again.
  if (["drawer-edge", "drawer-split"].some((id) => $(id) && $(id).classList.contains("dragging"))) return;
  const m = dockMeasure();
  if (!m) return;
  // The chip, hint and pin are for 2+ panes: a pane added or closed changes whether they are drawn. A pin that can no
  // longer be seen (the panes are down to one) cannot be undone, so it ends; the dock follows focus from the next focus move.
  const multi = gridCols() > 1 ? "1" : "";
  if (dr.dataset.multi !== multi) {
    dr.dataset.multi = multi;
    if (!multi && drawerState.pinned) drawerState = { open: drawerState.open, sessionId: drawerState.sessionId, pinned: false };
    paintDrawerHead();
  }
  paintDrawerLayout(m.avail);
  paintDrawerSize();
}

// dockTreeReveal: something needs the explorer on screen (its strip, Go to file, Reveal in tree). A folded explorer opens as
// its column, which pushes the terminals (dockfit.js treeOpen); one already open, or no dock, changes nothing.
function dockTreeReveal() {
  clearTimeout(dockLingerTimer); // asked for by hand: it stays until it is closed
  const dr = $("drawer");
  if (!dr || dr.hidden || dr.dataset.folded !== "1" || dockTreeAsk !== null) return;
  dockTreeAsk = dockDrawn.fold;
  positionDrawer();
  dockRefit();
}

// dockTreeFold: the explorer opened from the strip folds again (Esc, a file opened from the column). Nothing to do
// for one that was not opened that way.
function dockTreeFold() {
  if (dockTreeAsk === null) return;
  dockTreeAsk = null;
  positionDrawer();
  dockRefit();
}

// dockOpenFromTree: a file is opened from the explorer's own rows (`open` does it). The first one brings the editor in, and
// in many windows that folds the explorer; it stands for one double-click longer, where it was, so the second click still
// lands on the row (it keeps the tab), and then folds. The terminals do not move: the dock already has its width. Where it
// has no room for both, the explorer folds at once. A row that held the keyboard hands it to the strip's Explorer button.
const DOCK_LINGER_MS = 500;
function dockOpenFromTree(open) {
  const only = dockOnlyTree();
  const inTree = () => $("drawer-tree").contains(document.activeElement);
  open();
  if ($("drawer").dataset.folded !== "1") return;
  const toStrip = () => { if (inTree() && $("drawer").dataset.folded === "1") $("drawer-strip-tree").focus({ preventScroll: true }); };
  if (!only || dockOnlyTree() || dockDrawn.dockW < DOCK_FLOORS.tree + DOCK_FLOORS.split + DOCK_FLOORS.editor) { toStrip(); return; }
  dockTreeReveal();
  dockLingerTimer = setTimeout(() => {
    const held = inTree();
    dockTreeFold();
    if (held) toStrip();
  }, DOCK_LINGER_MS);
}

// dockPartsAs: how the dock divides now under `o` = {explorer, explorerPx?}, with no transient open: {treeW, treeFolded}. null
// when nothing can be measured, or there is only the tree and so nothing to divide.
function dockPartsAs(o) {
  const m = dockMeasure();
  if (!m || dockOnlyTree()) return null;
  const how = { treeShare: dockTreeShare(), explorerPx: o.explorerPx !== undefined ? o.explorerPx : drawerSize.explorerPx, explorer: o.explorer };
  const lay = dockLayout(Object.assign({ avail: m.avail, cols: dockCols(), dockShare: drawerSize.width, treePx: drawerSize.only }, how));
  return lay.full || $("drawer").dataset.max === "1" ? dockFullLayout(Object.assign({ width: m.avail }, how)) : lay;
}

// dockExplorerChoose: the user opened (or folded) the explorer beside the editor, and it stays so for the next files and after
// a reload (#483). What the layout does by itself needs no choice, so then none is kept and the explorer goes on following the
// window. An open that this window cannot hold is not a choice either: dockStripOpen opens it as the transient column.
function dockExplorerChoose(open) {
  const auto = dockPartsAs({ explorer: null });
  if (!auto) return;
  let choice = null;
  if (auto.treeFolded === open) {
    choice = open ? "open" : "folded";
    if (open && dockPartsAs({ explorer: choice }).treeFolded) return;
  }
  setDrawerSize(Object.assign({}, drawerSize, { explorer: choice }));
}

// dockTreeFoldPress: the explorer column's own fold control (index.html #drawer-tree-fold). A column opened only for the
// moment folds as on Esc; one that stands there is folded for good (dockExplorerChoose). Focus goes to the strip's Explorer
// button, which takes the column's place, instead of dropping to the page with the control that has just gone.
function dockTreeFoldPress() {
  dockTreeFold();
  if ($("drawer").dataset.folded !== "1") dockExplorerChoose(false);
  const to = $("drawer-strip-tree");
  if (to && to.getClientRects().length > 0) to.focus();
}

// dockStripOpen: a press on the strip's Explorer or Changes: the explorer opens and stays open (dockExplorerChoose), or, where
// the window cannot hold it beside the editor, opens for the moment (dockTreeReveal). The strip is not drawn while the column is open, so focus
// goes in with it rather than to a button that has just gone: a tree row, or when the tree has not loaded one yet its
// Go to file field, or (a workspace the fs API refuses hides both) the dock's Close button.
function dockStripOpen() {
  dockExplorerChoose(true);
  dockTreeReveal(); // nothing to do when the choice opened it
  const to = [$("drawer-tree").querySelector('.ft-node[tabindex="0"]'), $("drawer-goto-in"), $("drawer-x")].find((n) => n && n.getClientRects().length > 0);
  if (to) to.focus();
  // The open file is revealed now (it could not be while the column was folded), and becomes the Tab stop: focus follows it
  // there unless the user has moved it meanwhile (dockreveal.js).
  if (typeof dockRevealNow !== "function") return;
  dockRevealNow().then((ok) => {
    const row = ok && $("drawer-tree").querySelector('.ft-node[tabindex="0"]');
    if (row && to && document.activeElement === to && row !== to) row.focus({ preventScroll: true });
  });
}

// dockRefit: the grid's width changed (the dock opened, closed or was resized), so the visible terminals refit. Each
// one's own ResizeObserver does it too; this is what the sidebar splitter does on release, asked once on the next frame,
// once the new widths are laid out.
let dockRefitQueued = false;
function dockRefit() {
  if (dockRefitQueued || typeof fitAll !== "function") return;
  dockRefitQueued = true;
  requestAnimationFrame(() => {
    dockRefitQueued = false;
    fitAll();
  });
}

// restoreDrawerNodes puts every moved node back exactly where it came from and
// closes the drawer. Run on the crossing into mobile. The Files viewer is let
// go too (a dirty one is kept whole for the next desktop drawer: see
// drawerFilesDetach); no prompt can stop a resize. Every pane goes back to
// Terminal as well: mobile has no pane views.
function restoreDrawerNodes() {
  if (typeof drawerFilesDetach === "function") drawerFilesDetach();
  for (const [node, o] of drawerOrigins) {
    if (o.next && o.next.parentNode === o.parent) o.parent.insertBefore(node, o.next);
    else o.parent.appendChild(node);
  }
  drawerOrigins.clear();
  drawerState = { open: null, sessionId: null, pinned: false };
  dockTreeAsk = null;
  const dr = $("drawer");
  if (dr) { dr.hidden = true; dr.dataset.kind = ""; }
  paintDrawerMax(false, false);
  for (const c of cells) c.setView("terminal");
}

// steerViaPaneView is setSteerOpen's desktop route (steerrail.js): the rail
// never docks on desktop; opening it opens the focused pane's Access view
// (its agent, never a docked shell), closing it returns that pane to Terminal.
// false on mobile, where setSteerOpen keeps its own behaviour.
function steerViaPaneView(open) {
  if (!drawerDesktop()) return false;
  if (open) { openPaneView(null, "access"); return true; }
  if (focusedCell && focusedCell.view === "access") focusedCell.setView("terminal");
  return true;
}

// paintSteerToggle: the ◧ toggle's aria-pressed follows steerOpen(), so on
// desktop it is pressed while the focused pane shows Access, however the view
// got there (header tab, palette, sub-line) or left (Terminal, another pane
// focused). Called from Cell._syncView and setFocusedCell (tabs.js). On mobile
// steerOpen() is the rail's own state, the same value setSteerOpen writes.
function paintSteerToggle() {
  const t = $("steer-toggle");
  if (t) t.setAttribute("aria-pressed", steerOpen() ? "true" : "false");
}

$("drawer-x").onclick = () => closeDrawerFor();
$("drawer-pin").onclick = () => toggleDrawerPin();
$("drawer-strip-tree").onclick = () => dockStripOpen();
$("drawer-strip-changes").onclick = () => {
  // "Open the explorer at Changes": a collapsed Changes opens (P3).
  if (typeof dockSecOpen === "function") dockSecOpen("changes");
  dockStripOpen();
};
$("drawer-strip-goto").onclick = () => drawerGoFocus();
$("drawer-tree-fold").onclick = () => dockTreeFoldPress();

// --- Files dock size (#34): drawersize.js stores, dockfit.js decides, this applies ------
// Two separators: the dock's left edge (its share of the pane area, the grid plus the
// dock) and the splitter between the editor and the explorer (the explorer's px).
// dockLayout turns them into widths and holds the floors; a stored one
// that cannot be drawn is not an error, it is drawn as near as it can be.
function drawerStorage() {
  try { return window.localStorage; } catch (_) { return null; }
}
let drawerSize = loadDrawerSize(drawerStorage());

// drawnShare: the share a separator is drawn at, for a key press to step from (what is on screen, not what is stored,
// which dockLayout may have held back). null while the dock is not on screen.
function drawnShare(kind) {
  const d = dockDrawn;
  if (kind === "width") return d.avail > 0 && d.dockW > 0 ? d.dockW / d.avail : null;
  return d.dockW > 0 ? d.treeW / d.dockW : null;
}

function setSplitAria(el, r, kind) {
  if (!el || typeof r !== "number") return;
  const a = splitAria(r, kind);
  el.setAttribute("aria-valuenow", String(a.now));
  el.setAttribute("aria-valuemin", String(a.min));
  el.setAttribute("aria-valuemax", String(a.max));
  el.setAttribute("aria-valuetext", a.now + "%");
}

// paintDrawerSize: the separators' aria values, from what positionDrawer drew.
function paintDrawerSize() {
  setSplitAria($("drawer-split"), drawnShare("tree"), "tree");
  const edge = $("drawer-edge");
  if (!edge || !dockOnlyTree()) { setSplitAria(edge, drawnShare("width"), "width"); return; }
  const px = dockDrawn.dockW;
  edge.setAttribute("aria-valuenow", String(Math.max(TREE_ONLY_MIN, px)));
  edge.setAttribute("aria-valuemin", String(TREE_ONLY_MIN));
  edge.setAttribute("aria-valuemax", String(TREE_ONLY_MAX));
  edge.setAttribute("aria-valuetext", px + " pixels");
}

// dockOnlyTree: is the dock drawn as only the tree now (paintDrawerLayout)? Its edge then sets the tree-only width, in px.
function dockOnlyTree() {
  const dr = $("drawer");
  return !!dr && dr.dataset.only === "1";
}

function setDrawerSize(next) {
  drawerSize = normalizeDrawerSize(next);
  saveDrawerSize(drawerStorage(), drawerSize);
  positionDrawer();
  dockRefit();
  if (typeof drawerGoPosition === "function") drawerGoPosition();
}

// dockTreeFromPointer: the explorer is the dock's right column, so its width is the distance from the pointer to the dock's
// right edge, which stays where it is whatever the dock's own width does meanwhile.
function dockTreeFromPointer(body, x) {
  if (!body || !(body.width > 0)) return null;
  return clampExplorer(body.left + body.width - x);
}

// dockSizeWith: drawerSize with a separator's new value. "width" is the dock's share: the edge makes the editor wider or
// narrower, not the explorer, so an explorer still stored as a share (before explorerPx) keeps the `tree` px it is drawn at
// (0: folded, nothing to keep). "tree" is the explorer's px, or null for its default; dragged, it is an explorer the user
// opened when by itself it would be narrower (the editor's 80 columns) or folded, and never one still stored as folded.
function dockSizeWith(kind, v, tree) {
  const next = Object.assign({}, drawerSize, kind === "width" ? { width: v } : { tree: TREE_DEFAULT, explorerPx: v });
  if (kind === "width") {
    if (tree > 0 && dockTreeShare() !== null && drawerSize.explorerPx === undefined) next.explorerPx = tree;
    return next;
  }
  if (v === null) return next;
  const auto = dockPartsAs({ explorerPx: v, explorer: null });
  const byHand = dockPartsAs({ explorerPx: v, explorer: "open" });
  if (byHand && !byHand.treeFolded) next.explorerPx = Math.min(v, byHand.treeW); // as wide as it is drawn, not as far as the pointer went
  if (auto && !byHand.treeFolded && byHand.treeW !== auto.treeW) next.explorer = "open";
  else if (next.explorer === "folded") next.explorer = null;
  return next;
}

// wireDrawerSplit: drag, arrow keys and double-click (reset) for one
// separator. Like the dock splitter (tabs.js), a drag writes only the CSS
// variables per move, against a box measured once at the press; the share is
// saved once, on release. Each move still goes through dockLayout, so the
// floors hold while the pointer is beyond them.
function wireDrawerSplit(el, kind) {
  if (!el) return;
  const width = kind === "width";
  // What the separator sets: the dock's edge is the dock's share, or the tree's own px while there is only the tree.
  const only = () => width && dockOnlyTree();
  const stored = (v, px, tree) => (px ? Object.assign({}, drawerSize, { only: v }) : dockSizeWith(kind, v, tree));
  const treeNow = () => ($("drawer").dataset.folded === "1" ? 0 : dockDrawn.treeW);
  el.addEventListener("pointerdown", (e) => {
    if (e.button !== 0 || el.classList.contains("dragging")) return; // one drag at a time
    const m = dockMeasure();
    if (!m) return;
    e.preventDefault();
    const pid = e.pointerId;
    el.setPointerCapture(pid);
    el.classList.add("dragging");
    // The dock's width is a share of the pane area, which the pointer is measured against from the area's right edge.
    const rect = width ? { left: m.left, width: m.avail } : $("drawer-body").getBoundingClientRect();
    const px = only();
    const tree0 = treeNow();
    let r = null;
    const move = (ev) => {
      if (ev.pointerId !== pid) return;
      const v = px ? treeOnlyFromPointer(rect, ev.clientX) : width ? drawerWidthFromPointer(rect, ev.clientX) : dockTreeFromPointer(rect, ev.clientX);
      if (v === null) return;
      r = v;
      paintDrawerLayout(m.avail, px ? { treePx: r } : !width ? { explorerPx: r, explorer: "open" }
        : tree0 > 0 && drawerSize.explorerPx === undefined ? { dockShare: r, explorerPx: tree0 } : { dockShare: r });
      paintDrawerSize();
    };
    const up = (ev) => {
      if (ev.pointerId !== pid) return;
      try { el.releasePointerCapture(pid); } catch (_) {}
      el.classList.remove("dragging");
      el.removeEventListener("pointermove", move);
      el.removeEventListener("pointerup", up);
      el.removeEventListener("pointercancel", up);
      el.removeEventListener("lostpointercapture", up);
      if (r !== null) { setDrawerSize(stored(r, px, tree0)); return; }
      positionDrawer(); // what a resize or a new strip asked for meanwhile was left for now
      dockRefit();
    };
    el.addEventListener("pointermove", move);
    el.addEventListener("pointerup", up);
    el.addEventListener("pointercancel", up);
    // A capture lost without pointerup (window blur, element hidden by Full mode)
    // still ends the drag, or "dragging" would stick and refuse every press.
    el.addEventListener("lostpointercapture", up);
  });
  el.addEventListener("dblclick", () => {
    setDrawerSize(stored(null, only()));
  });
  el.addEventListener("keydown", (e) => {
    // From what is drawn: a stored size the floors held back would otherwise take presses that move nothing.
    const v = only() ? stepTreeOnly(dockDrawn.dockW, e.key) : width ? stepSplit(null, e.key, kind, drawnShare(kind)) : stepExplorer(dockDrawn.treeW, e.key);
    if (v === null) return;
    e.preventDefault();
    setDrawerSize(stored(v, only(), treeNow()));
  });
}

// paintDrawerMax: Full mode's attributes and the toggle in the tab bar (#drawer-max, in #dock-acts). It says what pressing it
// does: Full, then Exit full; in forced Full mode, which has no pushed dock to go back to, Show terminal (it closes the dock).
// The label is the button's name, so it carries no pressed state. `forced` is Full mode the layout needs (positionDrawer),
// which Esc and Exit full must not undo. The agent strip follows (dockAgentSync).
function paintDrawerMax(on, forced) {
  const dr = $("drawer");
  const b = $("drawer-max");
  if (!dr) return;
  const was = dr.dataset.max === "1";
  if (on) dr.dataset.max = "1";
  else delete dr.dataset.max;
  if (on && forced) dr.dataset.forced = "1";
  else delete dr.dataset.forced;
  if (b) {
    const label = $("drawer-max-label");
    if (label) label.textContent = on ? (forced ? "Show terminal" : "Exit full") : "Full";
    b.title = forced ? "Close the dock to see the terminal" : on ? "Restore the dock's width (Esc)" : "Expand the dock over the panes";
  }
  if (typeof drawerGoPosition === "function") drawerGoPosition();
  if (typeof dockAgentSync === "function") dockAgentSync();
  if (was && !on && typeof seenLooked === "function") seenLooked(); // the panes are on screen again (rowseen.js)
}

// dockFullForget: a pane of session `sid` is pressed (tabs.js): Full does not come back over it.
function dockFullForget(sid) {
  if (dockFullLeft === sid) dockFullLeft = null;
  if (drawerHeld && drawerHeld.full === sid) drawerHeld.full = null;
}

// dockGiveWay: session `sid` is about to be opened by name, or for its prompt, and dockUncover would put a forced Full aside for it. With
// edits in it that is done now, before the focus moves: Files keeps them, so there is nothing to ask. True when it stepped aside.
function dockGiveWay(sid) {
  const dr = $("drawer");
  if (!dr || dr.hidden || dr.dataset.forced !== "1" || drawerState.sessionId === sid || !drawerHasUnsaved()) return false;
  drawerHold(null, sid);
  dockKeepOpen();
  return true;
}

// dockUncover: session `sid` waits for an answer, or its agent, its shell or a view of it was asked for by name (tabs.js filesOff), and
// Files stands over the panes. Full mode ends, and is kept for the session it was on before this one. A forced Full has no pushed
// dock: Files goes aside with its edits, as for a maximize, and is back when there is room. True when something was covered.
function dockUncover(sid) {
  dockFullForget(sid);
  const dr = $("drawer");
  if (!dr || dr.hidden || dr.dataset.max !== "1") return false;
  if (dr.dataset.forced === "1") {
    drawerHold(null, sid);
    dockKeepOpen();
    return true;
  }
  const from = dockFullAt === sid ? dockFullFrom : dockFullAt;
  setDrawerMax(false);
  if (from !== sid && from !== drawerState.sessionId) dockFullLeft = from;
  return true;
}

// dockTakeKeys: Files has followed the focus and stands over the panes: a keyboard given to one of them would type at a terminal
// nobody sees, so the file takes it. A macrotask later: whoever moved the focus is still giving it.
function dockTakeKeys() {
  const covers = () => { const dr = $("drawer"); return !!dr && !dr.hidden && dr.dataset.max === "1"; };
  if (!covers()) return;
  setTimeout(() => {
    const v = covers() ? dockAttached() : null;
    if (v && $("grid").contains(document.activeElement)) v.focusReader();
  }, 0);
}

// setDrawerMax: Full / Exit full and Esc. The dock changes geometry (over the panes, or beside them), so it is laid out again at once.
function setDrawerMax(on) {
  dockFullLeft = null;
  dockFullFrom = null;
  paintDrawerMax(on, false);
  positionDrawer();
  dockRefit();
}

// dockShowTerminal: leave Full mode for the terminal (the strip's button, the toggle in forced Full mode, Ctrl+`). Exit full
// puts the pushed dock back; forced Full has none, so it closes the dock, which a tab holding an edit holds behind its
// discard ask. The session's pane takes the keyboard back once Full mode is really over: at once for Exit full, and for the
// close when applyDrawer has applied it (`after`: after Discard, never after Cancel, so a dock that stays up keeps its
// focus). false when the dock is not in Full mode, so the shortcut leaves the key alone.
// `then` (optional) runs at that same moment, once Full mode is over and the terminal is on screen, and never when it stays: Insert at
// prompt, from the strip (dockAgentInsert) and from the selection bar (both through editorInsertLeavingFull), asks the insert decision
// from it, on the prompt that is now visible.
function dockShowTerminal(then) {
  const dr = $("drawer");
  if (!dr || dr.hidden || dr.dataset.max !== "1") return false;
  const sid = drawerState.sessionId;
  const focus = () => {
    const term = sid ? terminalTabFor(sid) : null;
    const cell = term ? cells.find((c) => c.tabs.includes(term)) : null;
    if (cell) {
      setFocusedCell(cell);
      if (halfOf(cell) === "shell") maxEnd(); // the terminal asked for is the hidden half
      if (cellTerminal(cell) === term) term.grabFocus();
    }
    if (typeof then === "function") then();
  };
  if (dr.dataset.forced === "1") {
    applyDrawer({ open: null, sessionId: sid }, { after: focus });
  } else {
    setDrawerMax(false);
    focus();
  }
  return true;
}

wireDrawerSplit($("drawer-edge"), "width");
wireDrawerSplit($("drawer-split"), "tree");
$("drawer-max").onclick = () => {
  const dr = $("drawer");
  if (dr.dataset.forced === "1") dockShowTerminal(); // the same press, worded Show terminal
  else setDrawerMax(dr.dataset.max !== "1");
};
$("dock-agent-term").onclick = () => dockShowTerminal();
$("dock-agent-ins").onclick = () => dockAgentInsert();
// Escape restores a maximized drawer (maxEscapeRestores decides). On the
// document, not the drawer: a tree row click leaves focus on body. The viewer
// toolbar's menus (viewertoolbar.js, which loads earlier) take focus when they
// open, so an open one is also checked by state (vtMenuOpen), and they mark the
// press used with preventDefault when they close on it. The tree's row menu
// takes no focus, so its open state is checked too. Not a capture listener: its
// preventDefault would stop the page host closing a page.
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  const dr = $("drawer");
  const t = e.target;
  const rm = $("ft-menu");
  const at = {
    where: t === document.body || t === document.documentElement ? "body" : dr && dr.contains(t) ? "drawer" : "other",
    owned: escOwnedBy(t),
    menuOpen: !!(vtMenuOpen() || (rm && rm.classList.contains("open"))),
    prevented: e.defaultPrevented,
  };
  // A forced Full mode has no pushed dock to go back to, so Esc leaves it be.
  if (maxEscapeRestores({ max: !!dr && dr.dataset.max === "1" && dr.dataset.forced !== "1", ...at })) {
    e.preventDefault();
    setDrawerMax(false);
    return;
  }
  // The explorer opened from the folded strip is as short-lived as Full mode, and Esc closes it in the same places and no others.
  if (dockTreeAsk !== null && maxEscapeRestores({ max: true, ...at })) {
    e.preventDefault();
    dockTreeFold();
  }
});
paintDrawerSize();
// Not in the observer's own callback: positionDrawer changes the grid's width (the dock is beside it), which this observer
// is also watching, and that raises "ResizeObserver loop completed with undelivered notifications" on the window. One run
// a frame at most, as credentials.js does for the same reason.
if (typeof ResizeObserver === "function") {
  let queued = false;
  new ResizeObserver(() => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => { queued = false; positionDrawer(); });
  }).observe($("grid"));
}

// renderRail48 paints the icon rail. It rebuilds, so it is guarded by a
// signature: the session list is replaced every three seconds, and a rebuild
// under the pointer swallows a click — the same trap setFocusedCell's comment
// in tabs.js records, where a full renderBar() ate the first press of every
// pane button. Nothing here holds a value, so a signature is all it needs.
let rail48Key = "";
// The brand mark above the rail's ☰ (spec 5.1): a copy of the sidebar top's
// logo, so the two cannot drift. Decorative; the page title names the app.
function railLogo() {
  const wrap = document.createElement("span");
  wrap.className = "rail-logo";
  wrap.setAttribute("aria-hidden", "true");
  const src = document.querySelector("#side-top .side-logo");
  if (src) wrap.appendChild(src.cloneNode(true));
  return wrap;
}
function renderRail48() {
  const rail = $("rail48");
  if (!rail) return;
  // Dots follow the sidebar's order (needs you first), as the Alt+N numbers do.
  const desk = typeof dkModelNow === "function" && typeof dkReady !== "undefined" && dkReady ? dkModelNow() : null;
  const items = railItems(jumpOrder(lastSessions, mobileActive(window.innerWidth)), { focusedId: selectedSessionId(), mac: IS_MAC, desk });
  // The one system-banner marker above the list (Plan 7 R19); null on a phone or with no banner.
  const marker = typeof sysRailMarkerModel === "function" ? sysRailMarkerModel() : null;
  const key = items.map((i) => [i.kind, i.id || "", i.activity, i.on ? 1 : 0, i.alert ? 1 : 0, i.elevated ? 1 : 0, i.title || "", i.dot ? i.dot.cls : "", i.disabled ? 1 : 0, i.gated ? 1 : 0].join(":")).join("|")
    + (marker ? "|m:" + marker.key + ":" + marker.title : "");
  if (key === rail48Key) return;
  rail48Key = key;
  const mk = (it) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "ri" + (it.on ? " on" : "") + (it.alert ? " alert" : "") + (it.elevated ? " is-elevated" : "") + (it.kind === "new" ? " add" : "") + (it.kind === "toggle" ? " tog btn btn-ghost btn-icon btn-sm" : "") + (it.kind === "desk" ? " desk" + (it.gated ? " desk-gated" : "") : "");
    b.setAttribute("aria-label", it.label);
    // A session's hover text is its bare name (the "waiting" suffix is in the
    // accessible name and the dot's colour); the toggle and add keep their label.
    b.title = it.kind === "session" ? it.title : it.label;
    if (it.kind === "session") {
      const d = document.createElement("span");
      // deskDot is the row's and the pane header's dot: an expired sign-in
      // blocks on you while the agent still works, and a finished turn is neutral.
      d.className = it.dot.cls;
      b.appendChild(d);
      // it.name, not it.label: label carries "— waiting for you" for the
      // button's accessible name, and a freshly-opened tab is titled from this
      // argument permanently (nothing re-syncs a tab title from a later poll).
      b.onclick = () => openTerminal(it.id, it.name);
    } else if (it.kind === "desk") {
      // Desk (#397): its glyph, the button's whole title as the hover; a disabled Desk still explains on click.
      b.appendChild(uiIcon("notebook-text", { size: 16 }));
      if (it.disabled) b.setAttribute("aria-disabled", "true");
      b.onclick = () => (it.disabled ? showToast(it.label, { error: true }) : deskClick());
    } else {
      b.textContent = it.glyph;
      b.onclick = it.kind === "toggle" ? toggleSidebar : () => openSpawnDialog();
    }
    return b;
  };
  const mid = document.createElement("div");
  mid.className = "rin";
  mid.replaceChildren(...items.filter((i) => i.kind === "session").map(mk));
  // Top to bottom (m1-2): the logo, the » that brings the sidebar back (level with the
  // sidebar's «), the primary +, the session dots, then the quota bars at the foot;
  // renderRateLimits fills the bars. Re-parked on every rebuild because
  // replaceChildren drops them.
  const tail = items.filter((i) => i.kind === "new" || i.kind === "desk").map(mk);
  rail.replaceChildren(railLogo(), mk(items[0]), ...tail, ...(marker ? [sysRailMarkerEl(marker)] : []), mid, railMeters());
  paintRailMeters();
}

// paintSideElevated: the sidebar footer's "● N elevated" (digest M6.4), red while
// any session has an AWS write window open. With none open it is not there at all:
// "0 elevated" is a line that says nothing. A lapsed window clears on the next
// poll. The ● is decoration (aria-hidden), so the accessible text is "N elevated".
function paintSideElevated() {
  const el = $("side-elevated");
  if (!el) return;
  const n = elevatedCount(lastSessions, Date.now());
  el.hidden = n === 0;
  el.classList.toggle("hot", n > 0);
  if (n === 0) { el.replaceChildren(); return; }
  const dot = document.createElement("span");
  dot.setAttribute("aria-hidden", "true");
  dot.textContent = "\u25CF";
  el.replaceChildren(dot, document.createTextNode(" " + n + " elevated"));
}

// paintSideHints: the sidebar top's palette and collapse buttons name their chord, from the
// registry (so it is the Mac spelling on a Mac, and a rebound key cannot leave it stale). The
// same text is the tooltip and the accessible name, as the frames draw it. The rail's » takes
// its from railItems.
function paintSideHints() {
  const set = (id, label, shortcut) => {
    const el = $(id);
    if (!el) return;
    const t = hintTitle(label, shortcut, IS_MAC);
    el.title = t;
    el.setAttribute("aria-label", t);
  };
  set("side-palette", "Command palette", "palette.open");
  set("side-collapse", "Hide sidebar", "sidebar.toggle");
}

// paintSideCost: the footer's "≈ $ today", the same sum the Analytics page shows
// as API value for today (summary over costTodayRange, folded and formatted like
// it; sideCostLabel words it). Only asked when the analytics feature is on; a
// failed read leaves it hidden, with no toast: the footer is a glance, not a
// place for errors.
let sideCostOn = false;
async function paintSideCost() {
  const el = $("side-cost");
  if (!el) return;
  if (!sideCostOn) { el.hidden = true; return; }
  // The footer is desktop-only: on mobile nothing shows the sum, so no fetch.
  if (mobileActive(window.innerWidth)) return;
  try {
    const r = costTodayRange(Date.now());
    const summary = await api("/api/analytics/summary?from=" + r.from + "&to=" + r.to);
    const lab = sideCostLabel(foldCostByDay((summary && summary.byDayModel) || []).totals.cost);
    el.textContent = lab.amount;
    const day = document.createElement("span");
    day.className = "xcost-day";
    day.textContent = " today";
    el.appendChild(day);
    el.title = lab.title;
    el.hidden = false;
  } catch (_) { el.hidden = true; }
}

// The rail's two mini quota bars (5h, week), from the same reading as the
// sidebar footer's meters: #limits-side holds the rendered .mtr rows, so this
// reads their fill rather than re-deriving the account and the window.
function railMeters() {
  const box = document.createElement("div");
  box.id = "rail-meters";
  box.className = "rail-meters";
  box.setAttribute("aria-hidden", "true");
  for (const k of ["5h", "wk"]) {
    const bar = document.createElement("span");
    bar.className = "rm";
    bar.dataset.win = k;
    bar.appendChild(document.createElement("i"));
    box.appendChild(bar);
  }
  return box;
}

function paintRailMeters() {
  const box = $("rail-meters"), src = $("limits-side");
  if (!box) return;
  const rows = src ? Array.from(src.querySelectorAll(".mtr")) : [];
  let any = false;
  for (const bar of box.children) {
    const row = rows.find((r) => r.firstElementChild && r.firstElementChild.textContent === bar.dataset.win);
    const fill = row && row.querySelector(".bar i");
    bar.hidden = !fill;
    if (fill) { bar.firstElementChild.style.width = fill.style.width; bar.classList.toggle("hot", row.classList.contains("hot")); bar.classList.toggle("unk", row.classList.contains("unk")); bar.classList.toggle("stale", row.classList.contains("stale")); any = true; }
  }
  box.hidden = !any;
}

// Live count of open MODAL dialogs, for shortcutContext (shell.js) and the
// page host's Esc. A desktop page (pagehost.js, `.as-page`) is not one: with
// Settings open as a page, a session jump (Mod+1..9) or a layout switch must still work, and
// they close the page on their way.
const dialogsOpen = () => document.querySelectorAll("dialog[open]:not(.as-page)").length;

// Per-pane collapse. The state is two independent booleans and both collapsed
// at once is legal — you get two header bars and an empty rail.
//
// This does NOT call renderGrid(): collapsing a pane rearranges space inside
// the sidebar only, and the terminal grid's width is unchanged. Hiding the
// whole sidebar does change that width, which is why toggleSidebar() refits
// and this does not.
// readCollapsed is the STORAGE read: boot's seed value, and togglePane's
// "what was it before this click" base. Anything that instead needs "what is
// collapsed right now" — a repaint, a guard — must read collapsedFromDOM()
// (shell.js) instead: storage is a snapshot another tab can move past, and a
// throwing write leaves it stale even in one tab.
function readCollapsed() {
  let raw = null;
  try { raw = localStorage.getItem(PANES_KEY); } catch (_) {}
  return loadCollapsed(raw);
}

function applyCollapsed(state) {
  const root = document.documentElement;
  root.classList.toggle("sessions-collapsed", state.sessions);
  root.classList.toggle("files-collapsed", state.files);
  const cv5 = $("sessions-cv"), cvF = $("files-cv");
  if (cv5) {
    cv5.textContent = state.sessions ? "▸" : "▾";
    cv5.setAttribute("aria-expanded", state.sessions ? "false" : "true");
    cv5.title = state.sessions ? "Expand sessions" : "Collapse sessions";
  }
  if (cvF) {
    cvF.textContent = state.files ? "▸" : "▾";
    cvF.setAttribute("aria-expanded", state.files ? "false" : "true");
    cvF.title = state.files ? "Expand files" : "Collapse files";
  }
  $("sessions-phd") && $("sessions-phd").classList.toggle("closed", state.sessions);
  $("files-phd") && $("files-phd").classList.toggle("closed", state.files);
  renderCollapsedSummaries(state);
}

// The summaries are what make a collapsed pane still worth looking at, so they
// have to keep updating while collapsed — this is called from the same places
// that repaint the session list and the tree root, not only on toggle.
function renderCollapsedSummaries(state) {
  const st = state || collapsedFromDOM();
  const pip = $("sessions-pip"), pipText = $("sessions-pip-text");
  if (pip && pipText) {
    const s = collapsedSummary("sessions", { waiting: waitingCount() });
    pipText.textContent = s.text;
    pip.hidden = !(st.sessions && s.dot);
  }
  const path = $("files-path");
  if (path) {
    const f = collapsedSummary("files", { root: ftRoot() });
    path.textContent = f.text;
    path.hidden = !(st.files && f.text);
  }
  // The mobile nav's Sessions pip tracks the same waiting count as the
  // collapsed sidebar's pip, refreshed on the same call rather than a
  // separate poll. renderMobileNav is a function declaration further down
  // this file, hoisted like waitingCount() above; it no-ops safely before
  // #mobile-nav exists in the DOM or on desktop (where it stays hidden).
  renderMobileNav();
  // Same reasoning for the Terminal screen's chip strip and key bar: repaint
  // on the existing poll refresh rather than adding a second one.
  renderMobileChips();
  renderMobileKeybar();
}

function togglePane(kind) {
  // Desktop ignores the legacy pane collapse (desktop.css): the list always
  // shows and the tree lives in the drawer. A toggle there would only write a
  // key the next phone-width visit obeys.
  if (!mobileActive(window.innerWidth)) return;
  const state = readCollapsed();
  state[kind] = !state[kind];
  try { localStorage.setItem(PANES_KEY, saveCollapsed(state)); } catch (_) {}
  applyCollapsed(state);
}

$("sessions-cv") && ($("sessions-cv").onclick = () => togglePane("sessions"));
$("files-cv") && ($("files-cv").onclick = () => togglePane("files"));

// U3: a collapsed pane IS its header bar — the caret is visually the pane's
// only affordance, but requiring that specific 11px target to re-expand it
// is unnecessarily small. Any click on the bar that isn't on one of the bar's
// own controls (the caret itself, +new, the file actions, the root input…)
// re-expands the pane the same way the caret does. Expanded, nothing changes:
// this only ever fires while .closed is present.
//
// Desktop only. On mobile, #files-phd is promoted into the Files screen's own
// topbar and CSS forces it to always read as open regardless of whatever
// .closed the desktop toggle last recorded (app.css's
// html.mobile-screen-files #files-phd rules) — so a stray tap on that bar
// must not silently flip hidden desktop state. #sessions-phd never renders at
// all on mobile (display: none), so it needs no such guard, but the same
// early return keeps both call sites identical.
function phdRowClick(kind) {
  return (e) => {
    if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
    if (!e.currentTarget.classList.contains("closed")) return;
    if (e.target.closest("button, input, a, select, textarea")) return;
    togglePane(kind);
  };
}
$("sessions-phd") && $("sessions-phd").addEventListener("click", phdRowClick("sessions"));
$("files-phd") && $("files-phd").addEventListener("click", phdRowClick("files"));

// Applying the collapsed state at boot happens later, in the boot sequence
// near initFileTree() — see the comment there. Assigning these two onclick
// handlers is safe here: it only creates closures, it does not call
// togglePane (and therefore does not touch lastSessions) until a real click.

// --- mobile shell -----------------------------------------------------------
// At <=700px the app is one screen at a time (Sessions / Terminal / Files),
// switched by #mobile-nav. Desktop is untouched: the class does nothing above
// the 700px breakpoint because every rule keyed off it lives inside that query.
//
// Defining this block here (rather than calling initMobileShell() here) is
// safe for the same reason applyCollapsed's boot-sequence comment below gives
// for itself: renderMobileNav() reads waitingCount(), which reads lastSessions
// — a `let` not yet initialized this early in the script. Only the CALL to
// initMobileShell() has to wait; the function declarations can live anywhere.
let _mobileScreen = loadScreen((() => { try { return localStorage.getItem(MOBILESHELL_KEY); } catch (_) { return null; } })());

function currentMobileScreen() { return _mobileScreen; }

function setMobileScreen(screen) {
  _mobileScreen = loadScreen(screen);
  const root = document.documentElement;
  for (const s of MOBILE_SCREENS) root.classList.toggle("mobile-screen-" + s, s === _mobileScreen);
  try { localStorage.setItem(MOBILESHELL_KEY, saveScreen(_mobileScreen)); } catch (_) {}
  renderMobileNav();
}

// The pip reuses waitingCount() — the SAME count the collapsed Sessions bar's
// pip uses (see renderCollapsedSummaries) — so the two can never drift and
// there is no second poll.
function renderMobileNav() {
  const nav = document.getElementById("mobile-nav");
  if (!nav) return;
  const model = navModel(_mobileScreen, waitingCount());
  for (const item of model) {
    const btn = nav.querySelector('[data-screen="' + item.screen + '"]');
    if (!btn) continue;
    btn.classList.toggle("on", item.active);
    btn.setAttribute("aria-current", item.active ? "page" : "false");
    const pip = btn.querySelector(".mn-pip");
    if (pip) { pip.hidden = item.pip <= 0; pip.textContent = item.pip > 0 ? String(item.pip) : ""; }
  }
}

function initMobileShell() {
  const nav = document.getElementById("mobile-nav");
  if (nav) nav.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-screen]");
    if (btn) setMobileScreen(btn.dataset.screen);
  });
  // The mobile Sessions screen draws its own full-width "+ new session" (M1)
  // below the list; it opens the same dialog as the spawn trigger. It wraps
  // openSpawnDialog itself rather than forwarding a click to #spawn-go: that
  // button is hidden on mobile, so its pending state would be invisible and a
  // slow loadProfiles would look dead here. Plain-text button, so the label
  // swap keeps no markup.
  const sgm = document.getElementById("spawn-go-mobile");
  if (sgm) sgm.addEventListener("click", () => withPending(sgm, "Opening…", () => openSpawnDialog()));
  setMobileScreen(_mobileScreen); // applies class + paints nav on boot
  renderMobileChips();
  renderMobileKeybar();
  renderMobileSnips();
  initMobileKeyboard();
}

// --- mobile terminal: session chip strip -----------------------------------
// The chips are every open tab — terminal AND viewer (U1) — across all
// panes; the Sessions screen stays the full launcher. One chip is active (the
// focused pane's active tab); tapping another switches which single pane the
// Terminal screen shows. This reuses the pane machinery — no parallel
// session model.
function openTerminalTabs() {
  const out = [];
  // Pane tabs only, cell order then tab order. Not eachTerminal: that also walks
  // desktop docks, whose shells have no pane tab to focus (mobile undocks a
  // shell when it is opened, see openTerminal).
  if (typeof cells !== "undefined") for (const c of cells) for (const t of c.tabs) if (t.kind === "terminal") out.push(t);
  return out;
}

// openMobileTabs: every open tab — terminal AND viewer — across all cells,
// in cell order then tab order (the ordering Cell.tabs already holds, and
// the one the desktop cell-bar itself paints in). U1: the mobile chip strip
// is the single switcher for BOTH kinds, so unlike openTerminalTabs above
// this does not filter by kind.
function openMobileTabs() {
  const out = [];
  if (typeof cells !== "undefined") for (const c of cells) for (const t of c.tabs) out.push(t);
  return out;
}

// cellOfTab: tabs carry no back-pointer to their Cell, so this is the honest
// implementation — scan the live cells for the one holding this tab. `cells`
// is tabs.js's module-level array; classic scripts share one global scope, so
// it is reachable here like any other global.
function cellOfTab(tab) {
  if (typeof cells === "undefined") return null;
  for (const c of cells) if (c.tabs.includes(tab)) return c;
  return null;
}

// focusMobileTab: kind-agnostic — a terminal tab and a viewer tab are both
// just Cell tabs, and cellOfTab/activate don't care which. Renamed from
// focusTerminalTab (U1): the chip strip now switches to either kind, and a
// viewer chip's focus button must be able to call this too.
function focusMobileTab(tab) {
  if (!tab || typeof setFocusedCell !== "function") return;
  const cell = cellOfTab(tab);
  if (!cell) return;
  // Same order tabs.js's own openTerminal uses: focus the cell, then make this
  // tab its active one (Cell has no separate "select" — activate() is both).
  setFocusedCell(cell);
  cell.activate(tab); // which paints the header, the chips and the answer strip (syncFocusedTree)
}

// Fix round 2: renderMobileChips runs on every ~3s session poll
// (refreshSessions -> renderCollapsedSummaries -> renderMobileChips), not
// only on navigation. Scrolling the focused chip into view on every one of
// those renders fought a manual scroll of an overflowing strip — the strip
// snapped back within one poll cycle even while the operator was browsing
// it. This remembers the tab object last scrolled to; shouldScrollToFocused
// (chipmodel.js) gates the scroll on that actually changing.
let _lastScrolledChip = null;

// U1: chips list every open tab — terminal AND viewer — as the single mobile
// switcher (the desktop per-cell .cell-bar is hidden at <=700px, see
// app.css). The pure decision (label/title/on/wait/closable per tab) lives
// in chipmodel.js's chipModel(); this function only turns that model into
// DOM. Each chip is a wrapper holding a focus button (`.chip-main`) plus,
// on the focused chip only, a SEPARATE close button (`.chip-x`) — never a
// <button> nested inside a <button>.
function renderMobileChips() {
  const strip = document.getElementById("term-chips");
  if (!strip) return;
  const tabs = openMobileTabs();
  // Design §2 A1: one tab needs no switcher (the header names it) and no ×; the row shows from two tabs up.
  strip.hidden = tabs.length < 2;
  const focused = (typeof focusedTab === "function") ? focusedTab() : null;
  const model = chipModel(
    tabs, focused,
    (t) => (typeof t.activity === "function" ? t.activity() : null),
    (t) => (typeof t.status === "function" ? t.status() : null),
  );
  strip.textContent = "";
  tabs.forEach((t, i) => {
    const c = model[i];
    const chip = document.createElement("span");
    chip.className = "chip" + (c.on ? " on" : "") + (c.wait ? " wait" : "") + (c.status ? " trouble" : "");

    const main = document.createElement("button");
    main.type = "button";
    main.className = "chip-main";
    main.title = c.title;
    main.setAttribute("aria-label", (c.kind === "viewer" ? "File: " : "Session: ") + c.label);

    if (c.kind === "viewer") {
      // A small square marker, not a round activity dot — a viewer has no
      // activity of its own. A CSS shape rather than a symbol-font glyph:
      // see the Nerd Font "glyphs vanish on retype" gotcha in this repo's
      // memory — a plain drawn shape can't have that failure mode.
      const vic = document.createElement("span");
      vic.className = "vic";
      vic.setAttribute("aria-hidden", "true");
      main.appendChild(vic);
    } else {
      // Reuse activity.js's own class map (the same one the session row and the
      // tab-bar dot use) rather than re-deriving a state string.
      const a = (typeof activityClass === "function" && typeof t.activity === "function")
        ? activityClass(t.activity(), typeof t.needWhy === "function" ? t.needWhy() : "") : { cls: "dot unknown", title: "" };
      const dot = document.createElement("span");
      dot.className = a.cls;
      dot.setAttribute("aria-hidden", "true");
      main.appendChild(dot);
    }

    const nm = document.createElement("span");
    nm.className = "cnm";
    nm.textContent = c.label;
    main.appendChild(nm);

    // m4: a transient connection state (the same t.status() the desktop
    // tab-bar's .tab-st reads), on ANY terminal chip — not only the focused
    // one, since the point is to see trouble on a session you switched away
    // from. chipModel already suppresses the healthy "connected" state.
    if (c.kind === "terminal" && c.status) {
      const st = document.createElement("span");
      st.className = "chip-st";
      st.textContent = c.status;
      main.appendChild(st);
    }

    // Context %, same field/format the tab strip's own usage readout uses
    // (tabs.js renderBar / app.js renderSession) — terminal chips only, and
    // only the focused one, matching the model's `on`.
    if (c.kind === "terminal" && c.on && typeof t.usage === "function") {
      const u = t.usage();
      if (u && typeof u.pct === "number") {
        const pct = document.createElement("span");
        pct.className = "u";
        pct.textContent = u.pct + "%";
        main.appendChild(pct);
      }
    }

    main.addEventListener("click", () => focusMobileTab(t));
    chip.appendChild(main);

    // Only the focused chip carries a close control (c.closable === c.on).
    // It does exactly what the desktop cell-bar's per-tab × does today:
    // closes the VIEW, never ends the session (End stays in the ⋯ sheet).
    if (c.closable) {
      const x = document.createElement("button");
      x.type = "button";
      x.className = "chip-x";
      x.textContent = "×";
      x.title = "Close tab";
      x.setAttribute("aria-label", "Close tab");
      x.addEventListener("click", (e) => {
        e.stopPropagation();
        if (typeof closeTabEverywhere === "function") closeTabEverywhere(t);
        // m2/M1: repaint right here rather than waiting for the next
        // /api/sessions poll (closeTab's own refreshSessions call) — on a
        // slow link the closed tab, and its ×, would otherwise keep showing
        // for the fetch latency, or until the next successful poll at all.
        renderMobileChips();
      });
      chip.appendChild(x);
    }

    strip.appendChild(chip);
  });
  // m11: keep the focused chip in view when the strip overflows — a newly
  // opened tab (or one switched to via swipe/spawn) can land off-screen even
  // though the topbar already names it. `block: "nearest"` keeps this from
  // ever scrolling the page itself: #term-chips is the only scrolling
  // ancestor in play (vertically it already fits), so only its own
  // horizontal scroll position moves.
  //
  // Fix round 2: gated on shouldScrollToFocused, not run unconditionally.
  // This function also runs on every ~3s session poll (see _lastScrolledChip
  // above); without the gate, a poll landing while the operator had manually
  // scrolled the strip to look at a DIFFERENT chip would snap it straight
  // back to the focused one. Reset the tracker when the strip empties so a
  // later re-open scrolls again rather than staying silently stuck on a tab
  // object that no longer exists.
  if (tabs.length === 0) {
    _lastScrolledChip = null;
  } else if (shouldScrollToFocused(focused, _lastScrolledChip)) {
    const onChip = strip.querySelector(".chip.on");
    if (onChip && typeof onChip.scrollIntoView === "function") {
      onChip.scrollIntoView({ block: "nearest", inline: "nearest" });
    }
    _lastScrolledChip = focused;
  }
  // The topbar mirrors this same focused-tab data (dot/name/context%), so
  // paint it right here rather than adding a second call at every one of
  // renderMobileChips' own call sites — the two can never drift apart.
  renderTermTopbar();
  // The ask strip under that header follows the same focused tab (tabs.js), for the same reason.
  if (typeof mobileAskSync === "function") mobileAskSync();
  // Under a file tab there is no terminal for the snippet row and the key bar to send to: phone.css hides #term-input
  // while html.mobile-file-tab is set. When they come back the terminal's pane is shorter again, so it refits.
  const root = document.documentElement;
  const was = root.classList.contains("mobile-file-tab");
  const hide = root.classList.toggle("mobile-file-tab", typeof mobileActive === "function" && mobileActive(window.innerWidth) && mobileKeysHidden(focused));
  if (was && !hide) requestAnimationFrame(() => focusedTerminal()?.fit());
}

// --- mobile terminal: session topbar (M2) -----------------------------------
// Same data source as the focused chip above (the focused TAB's own
// activity()/name/usage(), not a session lookup) so the dot and badge can
// never disagree with the chip strip. ⋯ is the one control that needs a real
// session object (openActionsSheet reads s.cwd/s.claude/etc. for the tier
// badge and menu rows) — sessionForTab looks that up by the tab's id, which
// IS the session id (tabs.js:691/807 construct TerminalTab(id, name) from a
// session's own id).
function sessionForTab(t) {
  return t ? lastSessions.find((s) => s.id === t.id) || null : null;
}

// U1: the focused tab can now be a viewer, not only a terminal. A viewer
// shows its basename as the name, a neutral dot (the same "dot unknown"
// fallback already used below for "no tab focused" — a viewer genuinely has
// no activity of its own, so this is not a special case, just that same
// fallback), no ctx badge, and ⋯ (session actions) hidden+disabled since the
// sheet needs a real session. sessionForTab already returns null for a
// viewer's synthetic "view:<path>" id, so ⋯'s own onclick stays a safe no-op
// even if this guard were ever bypassed — belt and suspenders, not the only
// guard.
function renderTermTopbar() {
  const bar = document.getElementById("term-topbar");
  if (!bar) return;
  if (typeof mobileActive !== "function" || !mobileActive(window.innerWidth)) return;
  const dot = document.getElementById("tt-dot");
  const kind = document.getElementById("tt-kind");
  const chips = document.getElementById("tt-chips");
  const nm = document.getElementById("tt-name");
  const ctx = document.getElementById("tt-ctx");
  const more = document.getElementById("tt-more");
  const st = document.getElementById("tt-st");
  if (!dot || !nm || !ctx) return;
  const t = (typeof focusedTab === "function") ? focusedTab() : null;
  const isViewer = !!(t && t.kind === "viewer");
  if (more) { more.hidden = isViewer; more.disabled = isViewer; }
  if (isViewer) {
    dot.className = "dot unknown";
    dot.title = "";
    dot.hidden = false;
    if (kind) { kind.textContent = ""; kind.hidden = true; }
    if (chips) chips.textContent = "";
    nm.textContent = t.name || "";
    nm.title = nm.textContent;
    ctx.textContent = "";
    ctx.hidden = true;
    // m4: a viewer has no connection state of its own — same reasoning as
    // the ctx badge above.
    if (st) { st.textContent = ""; st.hidden = true; }
    return;
  }
  const a = (t && typeof t.activity === "function")
    ? activityClass(t.activity(), typeof t.needWhy === "function" ? t.needWhy() : "") : { cls: "dot unknown", title: "" };
  dot.className = a.cls;
  dot.title = a.title;
  nm.textContent = t ? (t.name || t.id) : "";
  nm.title = nm.textContent;
  // The kit's header: the kind logo carries the state (as a session row's does), then the row's own chips (the host or
  // box chip, the account). A session the list does not know yet, or no logo (profiles not loaded), keeps the dot.
  const s = sessionForTab(t);
  const ak = s ? deskKindEl(s, { dot: deskDot(s) }) : null;
  if (kind) { kind.textContent = ""; if (ak) kind.append(ak); kind.hidden = !ak; }
  dot.hidden = !!ak;
  if (chips) { chips.textContent = ""; if (s) for (const c of rowChipEls(s, true)) chips.append(c); }
  const u = (t && typeof t.usage === "function") ? t.usage() : null;
  if (u && typeof u.pct === "number") {
    ctx.textContent = u.pct + "%";
    ctx.hidden = false;
  } else {
    ctx.textContent = "";
    ctx.hidden = true;
  }
  // m4: mirror the desktop tab-bar's .tab-st (t.status()), same source and
  // the same "connected" is suppressed rule (tabs.js renderBar) — the healthy
  // steady state carries no information, every other value is a real signal.
  if (st) {
    const rawStatus = (t && typeof t.status === "function") ? t.status() : "";
    const text = rawStatus && rawStatus !== "connected" ? rawStatus : "";
    st.textContent = text;
    st.hidden = !text;
  }
}

const ttBack = document.getElementById("tt-back");
if (ttBack) ttBack.onclick = () => setMobileScreen("sessions");
const ttMore = document.getElementById("tt-more");
if (ttMore) ttMore.onclick = () => {
  const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  const s = sessionForTab(t);
  if (s) openActionsSheet(s);
};

// --- mobile terminal: snippet row ------------------------------------------
// ^C is a control byte sent immediately (panic stop, one tap); continue/yes/no//
// are TEXT inserted via sendText (never auto-submits — the user presses Enter).
// The split is the whole point: a control byte through sendText would be dropped,
// and text through sendKey could carry a submitting newline.
function renderMobileSnips() {
  const row = document.getElementById("term-snips");
  if (!row) return;
  row.textContent = "";
  for (const s of SNIPPETS) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "snip" + (s.danger ? " dgr" : "") + (s.ghost ? " gh" : "");
    b.textContent = s.label;
    b.setAttribute("aria-label", s.key === "sigint" ? "interrupt" : s.label);
    b.addEventListener("click", () => onSnip(s));
    row.appendChild(b);
  }
}

function onSnip(s) {
  const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  if (!t) return;
  if (s.kind === "control") { t.sendKey(s.bytes); t.term.focus(); return; }
  if (s.kind === "text") { t.sendText(s.text); t.term.focus(); return; }
  // s.kind === "more": overflow snippets are a later addition; no-op for now
  // (the button exists per M2, its menu content is not in this slice).
}

// --- mobile terminal: 7-key accessory bar ----------------------------------
// Fixed seven keys (esc tab ctrl ↑ ↓ ↵ ⋯), never reshaped between keyboard
// states. Control keys write raw bytes via sendKey; ctrl is a latch that arms
// the next typed char (handled in TerminalTab.onInput). ⋯ reveals overflow keys.
const KEY_GLYPH = { esc: "esc", tab: "tab", ctrl: "ctrl", up: "↑", down: "↓", enter: "↵", more: "⋯",
                    left: "←", right: "→", pipe: "|", slash: "/", dash: "-", under: "_" };

function renderMobileKeybar() {
  const bar = document.getElementById("term-keybar");
  if (!bar) return;
  const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  const armed = !!(t && t.ctrlIsArmed && t.ctrlIsArmed());
  bar.textContent = "";
  for (const name of KEYBAR) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "key" + (name === "ctrl" && armed ? " armed" : "");
    b.dataset.key = name;
    b.textContent = KEY_GLYPH[name] || name;
    b.setAttribute("aria-label", name);
    b.addEventListener("click", () => onKeybarKey(name));
    bar.appendChild(b);
  }
}

function onKeybarKey(name) {
  const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  if (name === "more") { toggleKeybarMore(); return; }
  if (!t) return;
  if (name === "ctrl") { t.armCtrl(); renderMobileKeybar(); return; }
  const bytes = keyByte(name);
  if (bytes) t.sendKey(bytes);
  t.term.focus();  // keep the soft keyboard up after an accessory key
}

// The ⋯ popover: left/right arrows + a few symbols. Arrows send bytes; symbols
// insert TEXT (so a stray one never submits) via sendText. One pick closes it.
function toggleKeybarMore() {
  let pop = document.getElementById("keybar-more");
  if (!pop) {
    pop = document.createElement("div"); pop.id = "keybar-more";
    for (const name of KEYBAR_MORE) {
      const b = document.createElement("button"); b.type = "button"; b.className = "key";
      b.textContent = KEY_GLYPH[name] || name; b.setAttribute("aria-label", name);
      b.addEventListener("click", () => { onKeybarMoreKey(name); pop.classList.remove("open"); });
      pop.appendChild(b);
    }
    document.body.appendChild(pop);
  }
  const bar = document.getElementById("term-keybar");
  if (bar) { const r = bar.getBoundingClientRect(); pop.style.bottom = (window.innerHeight - r.top + 5) + "px"; }
  pop.classList.toggle("open");
}

function onKeybarMoreKey(name) {
  const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  if (!t) return;
  const bytes = keyByte(name);                       // left/right arrows
  if (bytes) { t.sendKey(bytes); t.term.focus(); return; }
  const text = SYMBOL_TEXT[name];                     // symbols are inserted text
  if (text) { t.sendText(text); t.term.focus(); }
}

// --- mobile terminal: soft-keyboard sizing ---------------------------------
// When the soft keyboard opens, visualViewport.height shrinks but 100vh does
// NOT — so a 100vh pane hides behind the keyboard. Size the mobile shell from
// visualViewport.height instead, hide the bottom nav + chip strip while it is
// up (M3), and refit xterm to the new height. Feature-detected: without
// visualViewport we leave the plain layout alone (no keyboard awareness).
function initMobileKeyboard() {
  const vv = window.visualViewport;
  if (!vv) return; // graceful fallback: no dynamic sizing on old browsers
  const apply = () => {
    const open = mobileActive(window.innerWidth) && keyboardOpen(window.innerHeight, vv.height, 120);
    document.documentElement.classList.toggle("kbd-open", open);
    document.documentElement.style.setProperty("--vvh", vv.height + "px");
    const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
    if (t && typeof t.fit === "function") requestAnimationFrame(() => t.fit());
  };
  vv.addEventListener("resize", apply);
  vv.addEventListener("scroll", apply);
  apply();
}

// onTerminalSwipe moves the focused pane one session left/right, cycling
// TERMINAL tabs only (openTerminalTabs, not the chip strip's openMobileTabs)
// — a swipe is bound to xterm, so a focused viewer has no gesture to drive
// this, and a viewer chip never counts as a stop along the way. "next" (drag
// left) goes forward, "prev" back. Clamped at the ends — a swipe past the
// last session does nothing rather than looping, so you always know where
// the edges are.
function onTerminalSwipe(dir) {
  const tabs = openTerminalTabs();
  if (tabs.length < 2) return;
  const cur = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
  let i = tabs.indexOf(cur);
  if (i < 0) i = 0;
  const j = dir === "next" ? Math.min(i + 1, tabs.length - 1) : Math.max(i - 1, 0);
  if (j !== i) focusMobileTab(tabs[j]);
}

// Shortcut hint: the right-hand half of the permanent #hint status bar
// (no dismiss; a status bar you can't turn off, unlike the old
// tips bar it replaced). The runtime tag ("runc"/"sysbox") depends on
// boxRuntime, which is only known once /api/meta answers, so this must only
// ever be called from updateStatusLine() (runs post-boot, and again whenever
// sessions/meta refresh) — never at parse time: boxRuntime is a `let`
// declared far below in this file, and calling this before that declaration
// line has executed throws a TDZ ReferenceError that aborts the rest of
// app.js (blank footer AND no sidebar/sessions/terminals — this exact bug
// shipped once when an earlier IIFE called it at parse time; caught in
// review, since app.js isn't executed under node --test).
function hintShortcuts() {
  // Reuse tier.js's own runtime label (the same string the sidebar's tier
  // badge tooltip uses) rather than re-deriving "runc"/"sysbox" here.
  const runc = tierRuntimeLabel(boxRuntime);
  // Every chord named here is rendered from the registry (shortcuts.js), so the
  // bar cannot drift from the keys that work. The session jump is Mod+digit
  // (Cmd on macOS, Ctrl elsewhere), shown as the 1-9 range.
  return `${runc} · ${shortcutHint("palette.open", IS_MAC)} palette · ${shortcutHint("sidebar.toggle", IS_MAC)} sidebar`
    + ` · ${jumpHint(1, IS_MAC)}-9 session · ${shortcutHint("help.open", IS_MAC)} shortcuts`;
}

// shortcutsGridEl: the desktop's Keyboard shortcuts body (frame M5.3), from helpGrid (shortcuts.js): two columns
// of groups, a row per shortcut (its label, then its keys as the kit's .kbd chips, "or" between alternatives).
// Built with createElement and textContent, never innerHTML.
function shortcutsGridEl(grid) {
  const mk = (tag, cls, text) => {
    const n = document.createElement(tag);
    n.className = cls;
    if (text !== undefined) n.textContent = text;
    return n;
  };
  const cols = mk("div", "sc-cols");
  for (const col of grid) {
    const colEl = mk("div", "sc-col");
    for (const g of col) {
      const grp = mk("div", "sc-grp");
      grp.append(mk("div", "grp-label", g.group));
      for (const r of g.rows) {
        const row = mk("div", "sc-row");
        const chord = mk("span", "sc-chord");
        r.alts.forEach((alt, i) => {
          if (i) chord.append(mk("span", "sc-word", "or"));
          for (const t of alt) chord.append(t.kbd !== undefined ? mk("kbd", "kbd", t.kbd) : mk("span", "sc-word", t.text));
        });
        row.append(mk("span", "sc-label", r.label), chord);
        grp.append(row);
      }
      colEl.append(grp);
    }
    cols.append(colEl);
  }
  return cols;
}

// showShortcuts: the read-only "Keyboard shortcuts" dialog (palette command,
// desktop, Mod+/ and ?, Settings, About). The rows come from the registry (shortcuts.js).
// Desktop: two columns of key chips (shortcutsGridEl), no footer and no Close button (the X is the
// close), no Runtime line (Settings › About shows the box runtime) (F29, M5.3). Only .keys sizes the
// dialog, so the grid does not also ask for the wide card.
// Phone: the text goes in through textContent in askDialog, each row stacking (keys, then the
// description indented) because the aligned columns are wider than the dialog, then the Runtime
// line and Close. Decided when it opens (#59).
function showShortcuts() {
  if (!mobileActive(window.innerWidth)) {
    return askDialog({
      title: "Keyboard shortcuts",
      info: true,
      footless: true,
      cls: "keys",
      wide: false,
      extra: [shortcutsGridEl(helpGrid(IS_MAC))],
    });
  }
  // Next that needs you works where the sidebar groups are, so the phone's dialog does not list it.
  // The F6 region cycle has no regions to walk on a phone either.
  // The dock's Full mode is the desktop's too.
  const desktopOnly = ["session.nextNeeds", "pane.maximize", "ui.regionNext", "ui.regionPrev", "dock.showTerminal"].map((id) => scEntry(id).label);
  const rows = helpRows(IS_MAC).filter((r) => !desktopOnly.includes(r.label));
  return askDialog({
    title: "Keyboard shortcuts",
    body: helpTextStacked(rows, tierRuntimeLabel(boxRuntime)),
    confirmLabel: "Close",
    info: true,
  });
}

// updateStatusLine keeps the bottom bar describing the current state. Everything
// it shows duplicates something already on screen — the env badge, the sessions
// count, the focused pane. The bar is now a permanent status bar with no dismiss.
function updateStatusLine() {
  const env = $("status-env");
  if (env && window.__envLabel) env.textContent = window.__envLabel.toUpperCase();
  const s = $("status-sessions");
  if (s) {
    const n = lastSessions.length;
    s.textContent = n === 1 ? "1 session" : n + " sessions";
  }
  const boxed = $("status-boxed");
  if (boxed) {
    // Same boxed-determination the sidebar tier badge uses — do not
    // re-derive it here.
    const m = lastSessions.filter((sess) => {
      const t = tierBadge(sess, boxRuntime);
      return t && t.text === TIER_BOX;
    }).length;
    boxed.textContent = m === 1 ? "1 boxed" : m + " boxed";
  }
  const cwd = $("status-cwd");
  if (cwd) {
    const t = (typeof focusedTerminal === "function") ? focusedTerminal() : null;
    cwd.textContent = t && t.cwd ? shortPath(t.cwd) : "";
  }
  const hintText = $("hint-text");
  if (hintText) hintText.textContent = hintShortcuts();
}

// renderRateLimitsInto paints the account 5h/weekly usage meters into a given
// host element (replacing its previous children) and returns how many meters
// it appended. Each window renders independently: an absent one contributes
// no meter at all, and if neither is present the host ends up empty (count
// 0) so a caller can hide its container rather than showing a 0% row.
//
// Built with createElement and textContent, never innerHTML — these values
// come from a file on disk written by an external hook.
//
// limitLine is the desktop sidebar's alone (#limits-side): a window at 100% or more
// swaps its percentage for "limit reached · resets 25m" instead of a number that
// reads like 78%. The header meters and the phone's band keep the percentage and the
// countdown; the line is no alert, so no amber and no notification ride on it.
function renderRateLimitsInto(host, rl, limitLine) {
  host.replaceChildren();
  const now = Math.floor(Date.now() / 1000);
  const windows = [["5h", rl && rl.five_hour], ["wk", rl && rl.seven_day]];
  let count = 0;
  for (const [label, win] of windows) {
    const m = meterModel(label, win, now);
    if (!m) continue;
    const el = document.createElement("div");
    el.className = "mtr";
    if (m.hot) el.classList.add("hot");
    if (m.unknown) el.classList.add("unk");
    // Staleness is per reading: the age belongs to this window's own number (a
    // window past its reset shows none, so has none).
    const note = m.unknown ? "" : acctAgeNote(acctWinAge(win, rl, now));
    if (note) el.classList.add("stale");
    const name = document.createElement("span");
    name.textContent = m.label;
    const bar = document.createElement("span");
    bar.className = "bar";
    const fill = document.createElement("i");
    fill.style.width = m.width;
    bar.appendChild(fill);
    const atLimit = !!limitLine && m.limit;
    const pc = document.createElement("span");
    pc.className = "pc";
    pc.textContent = m.unknown ? "–" : m.pct + "%";
    pc.hidden = atLimit;
    const rs = document.createElement("span");
    rs.className = atLimit ? "rs limit" : "rs";
    rs.textContent = atLimit ? m.limitText : m.reset;
    // A narrow sidebar cuts the line short: the full text is the title too.
    if (atLimit) rs.title = m.limitText;
    el.append(name, bar, pc, rs);
    if (note) {
      const ag = document.createElement("span");
      ag.className = "acct-age";
      ag.textContent = note;
      el.appendChild(ag);
    }
    // The bar carries no text, so the meter needs an accessible name of its own.
    el.setAttribute("role", "img");
    el.setAttribute("aria-label", (m.unknown ? m.label + " window reset, usage unknown" : m.label + " usage " + m.pct + "%, " + (atLimit ? m.limitText : m.reset)) + (note ? ", " + note : ""));
    host.appendChild(el);
    count++;
  }
  return count;
}

// renderRateLimits paints one agent account's 5h/weekly usage into the header
// and, when present, mirrors the same meters into the mobile Sessions-screen
// band (#limits-mobile, slice 5a). rl is /api/meta.rate_limits — a map keyed
// by account (acctLimitsMap also takes the pre-accounts flat shape). The
// account shown is the focused session's (headerAccount, accounts.js), else
// the default; a non-default one is labelled. A meter whose own reading is older
// than ACCT_STALE_SEC is dimmed and carries its age (renderRateLimitsInto), so
// it is never read as current. The mobile slot is
// hidden by count rather than by html-string truthiness (there is no html
// string — renderRateLimitsInto builds DOM nodes) so an absent reading
// vanishes the band cleanly instead of leaving an empty 0% row.
function renderRateLimits(rl) {
  const name = headerAccount();
  acctHeaderShown = name;
  const now = Math.floor(Date.now() / 1000);
  // One reading for every meter: the highest still-live one, so two sessions on
  // one token do not make the header flip between their numbers (acctBestLimits).
  const lims = acctBestLimits(acctLimitsMap(rl)[name] || null, now);
  const age = acctLimitsAge(lims && lims.updated_at, now);
  for (const id of ["limits", "limits-mobile", "limits-side"]) {
    const host = document.getElementById(id);
    if (!host) continue;
    const count = renderRateLimitsInto(host, lims, id === "limits-side");
    if (count && name !== ACCT_DEFAULT) {
      const lab = document.createElement("span");
      lab.className = "acct-lab";
      lab.textContent = name;
      host.prepend(lab);
    }
    host.title = count ? (name + " · updated " + age.text) : "";
    if (id === "limits-mobile" || id === "limits-side") host.hidden = count === 0;
  }
  paintRailMeters(); // the rail's mini bars mirror #limits-side
}

// --- sidebar: session list ---------------------------------------------------
function emptyLi(text) {
  const li = document.createElement("li");
  li.className = "empty";
  li.textContent = text;
  return li;
}
// killing holds ids whose teardown is in flight, so the killing state is
// re-applied on every poll re-render (not just at click time).
const killing = new Set();

// openPeekId is the one expanded row. One at a time: the sidebar is 279px wide
// and several open bodies turn the session list into a scroll.
let openPeekId = null;
// lastPeek caches the most recently fetched peek ({ id, text, pending }). The
// sidebar re-renders the whole list on every poll and re-invokes togglePeek to
// keep an open row expanded (Step 4 below); without a cache that re-invocation
// would blank the body to "Loading…" every few seconds while the fetch is in
// flight, flashing in the reader's face. Cleared on collapse so opening a
// different session never shows a stale row's text.
let lastPeek = null;
// replyDrafts holds the in-progress reply text of each session (id -> text)
// across a jump to another session and back, and across a poll
// re-render for the case where the reply <input> is NOT focused when a poll
// lands (e.g. right after the operator clicks the opt-in checkbox) — without
// it, that rebuild would silently drop whatever had been typed.
//
// It does NOT try to reconstruct focus or caret position. An earlier version
// did (tracking a "focused" flag and calling input.focus() on the new node),
// but removing a focused element from the DOM fires a native, synchronous
// blur on it — so by the time togglePeek's rebuild ran, the flag it read had
// already been set back to false by that blur, and the reconstruction never
// fired. Net effect measured live: the cursor silently dropped out of the
// reply box every ~3s while the operator was still typing, and never came
// back — worse than the bug this mechanism exists to prevent. Reconstructing
// focus across a real node swap is not reliable, so replyFocused (below)
// takes the other approach: stop the swap from happening at all while the
// input is focused, the same way `editing` (below, for inline rename)
// already stops the poll from destroying an in-progress rename.
const replyDrafts = new Map();
// replyFocused mirrors `editing`'s guard shape (see refreshSessions): while
// true, the background poll must not rebuild the session list, because that
// would destroy the focused reply <input> out from under the operator. Set
// by the input's own focus/blur, so it cannot latch on past the operator
// actually leaving the field.
let replyFocused = false;
// pendingSends: session ids with a message request currently in flight, kept
// at module scope like openPeekId / lastPeek / replyDrafts above — NOT as a
// local `sending` inside togglePeek's closure, because that closure does not
// reliably outlive one send. refresh() (below) writes `input.disabled =
// closed` on every call, and disabling a focused field blurs it; the blur
// handler clears replyFocused, which is the one thing holding refreshSessions
// back from rebuilding the row (see holdList). So the very next 3s poll can
// tear down this composer and build a fresh one — with its own local
// `sending` starting back at `false` — while the original request is still
// in flight. A flag that must survive a rebuild the poll can trigger has to
// live somewhere the rebuild does not reach.
let pendingSends = new Set();
// replyFlash: the line a finished send leaves under the reply field, per session
// ({ text, until } in ms): "Sent" for REPLY_SENT_MS, or why the send failed for
// REPLY_ERROR_MS (long enough to read after looking away, short enough not to
// outlive the state it described; the next try clears it). Module level for the
// reason pendingSends is: the 3 s poll rebuilds the strip while a send just
// landed, and a line kept in the closure would go with the old field.
// buildReplyComposer's refresh() reads it, so a rebuilt field shows what is left.
const REPLY_SENT_MS = 2000;
const REPLY_ERROR_MS = 30000;
let replyFlash = new Map();
// cardExpanded: desktop needs-you cards currently showing their full message
// instead of cardContent's one-line text. Page-local, keyed by session id —
// unlike openPeekId this is NOT "one at a time": several waiting sessions can
// each have their card expanded together. Fed into rowLocal/rowSig (like
// `sending` above) so an expanded card survives a 3s poll that changes
// nothing else, and pruned in refreshSessions once a session stops waiting.
let cardExpanded = new Set();
// cardPeekCache: the last full-text fetch per expanded card ({text, muted}),
// so a poll-triggered rebuild of an already-expanded card does not flash back
// to "Loading…" for a fetch it already made. Cleared alongside cardExpanded.
let cardPeekCache = new Map();
// cardAskSeen: for an expanded card, the ask_full it showed when it was
// expanded — Yes/No unlock only for that exact command (answerState), and a
// different one arriving collapses the card (refreshSessions).
let cardAskSeen = new Map();
// pendingAnswers: sessions with an /answer in flight (the double-click latch;
// module-level for the same reason pendingSends is — a poll can rebuild the
// card mid-request). Fed into rowLocal/rowSig.
let pendingAnswers = new Set();

// syncMaskHint keeps the display-mask note as the sibling right after `anchor`
// (a text block already in the DOM): present iff the text shown there carries a
// mask token. textContent only; the hint is a fixed string, the text is data.
function syncMaskHint(anchor, text) {
  if (!anchor) return;
  const next = anchor.nextElementSibling;
  const have = next && next.classList.contains("maskhint") ? next : null;
  const msg = maskHint(text);
  if (!msg) { if (have) have.remove(); return; }
  if (have) { have.textContent = msg; return; }
  const p = document.createElement("p");
  p.className = "tiny mut maskhint";
  p.textContent = msg;
  anchor.after(p);
}

// peekRowFor: the answer block belonging to a row, if it is open. A sibling,
// not a child — see the stylesheet for why the amber column needs it there.
function peekRowFor(li) {
  const n = li && li.nextElementSibling;
  return n && n.classList && n.classList.contains("peek") ? n : null;
}

// sendReplyFor posts one reply for session `s` and reports the outcome the
// same way everywhere: a toast, and (via `onFail`, when given) the exact
// message text a caller wants to keep showing after the toast fades. It is
// the ONE place the 403/409/410/400 mapping lives — extracted out of
// togglePeek's composer so the mobile reply sheet (openReplySheet) can share
// it without a live `<li>` to close over. Returns true on success (204),
// false otherwise; never throws. opts.quiet: no "Sent" toast, for the desktop
// composer, which says it under its own field (F65); an error still toasts.
async function sendReplyFor(s, text, onFail, opts) {
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/message", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text: text }),
    });
    if (res.status === 204) {
      if (!(opts && opts.quiet)) showToast("Sent");
      return true;
    }
    // Distinct statuses carry distinct meanings — say which one happened.
    // Routed through showToast, not just a caller-owned element: a poll can
    // rebuild the inline composer's row (detaching its `why` span) while the
    // request is still in flight, the same reason cb.onchange's failure path
    // already toasts instead of relying solely on an in-row element.
    const said = await refusalOf(res);
    const msg =
      res.status === 403 ? "Replies are not enabled for this session." :
      res.status === 409 ? said || "Session is not ready for a message right now." :
      res.status === 410 ? "That session is gone." :
      res.status === 400 ? "That text was rejected." :
      "Send failed (" + res.status + ").";
    if (onFail) onFail(msg);
    showToast(msg, { error: true });
    return false;
  } catch (_) {
    const msg = "Send failed: no connection.";
    if (onFail) onFail(msg);
    showToast(msg, { error: true });
    return false;
  }
}

// postReplyable grants or revokes a session's sidebar-reply opt-in. true on a
// 2xx; never throws. Shared by the peek checkbox and the needs-you card's
// "Enable replies".
async function postReplyable(id, want) {
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(id) + "/replyable", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ replyable: want }),
    });
    return res.ok;
  } catch (_) {
    return false;
  }
}

// buildEnableRepliesButton is the ONE "Enable replies" control: the needs-you
// card, the steer rail composer and the pane reply strip all use it. It grants
// the opt-in, re-polls (every gate re-reads `replyable` from the fresh list),
// then runs `after` — the card uses it to focus its new reply field.
function buildEnableRepliesButton(id, after) {
  const en = document.createElement("button");
  en.type = "button";
  en.className = "btn";
  en.textContent = "Enable replies";
  en.title = "Allow answering this session from CuliBox";
  en.onclick = async (e) => {
    e.stopPropagation();
    en.disabled = true;
    if (!(await postReplyable(id, true))) {
      en.disabled = false;
      showToast("Could not change the reply setting", { error: true });
      return;
    }
    await refreshSessions();
    en.disabled = false;
    if (after) after();
  };
  return en;
}

// sendAnswer answers a permission prompt with ONE key (chosen by the server:
// "1" or Esc), for exactly the command this card rendered — the body carries
// sha256Hex(ask_full), and the server refuses (409) a prompt that changed
// since. Whatever happens the card collapses: another prompt often follows a
// Yes at once, and it must be expanded and read before it can be answered.
async function sendAnswer(s, choice) {
  if (pendingAnswers.has(s.id) || !s.ask_full) return;
  pendingAnswers.add(s.id);
  let status = 0, msg = "";
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/answer", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ choice: choice, ask_sha256: sha256Hex(s.ask_full) }),
    });
    status = res.status;
    if (!res.ok) { try { msg = ((await res.json()) || {}).error || ""; } catch (_) {} }
  } catch (_) {
    status = 0;
  }
  cardExpanded.delete(s.id);
  cardPeekCache.delete(s.id);
  cardAskSeen.delete(s.id);
  pendingAnswers.delete(s.id);
  if (status === 204) showToast(choice === "yes" ? "Answered Yes" : "Answered No");
  else showToast(answerErrorText(status, msg), { error: true });
  await refreshSessions();
}

// postSessionAction: POST /api/sessions/{id}/{action}, with no body, or `body` as JSON
// when one is given. Resolves to
// the Response; never throws — a failed request resolves to {ok:false,status:0}.
// It gives up after `ms` (deadline.js; #257): the result is then also {timedOut:true,
// error}, which showActionTimeout words. The server still finishes what it was asked,
// so a late success is what the next poll shows.
async function postSessionAction(id, action, ms = ACTION_TIMEOUT_MS, body) {
  const init = body ? { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : { method: "POST" };
  try {
    return await withDeadline(ms, (signal) => fetch("/api/sessions/" + encodeURIComponent(id) + "/" + action, Object.assign({ signal }, init)));
  } catch (e) {
    const out = { ok: false, status: 0, json: async () => null };
    if (e && e.timedOut) { out.timedOut = true; out.error = e; }
    return out;
  }
}

// showActionTimeout: the error toast of a session action that got no answer in time,
// the standard "Could not <what>." with the raw text behind Copy details (toastFailText),
// the same as an End that fails any other way.
function showActionTimeout(what, res) {
  const f = toastFailText(what, res.error);
  showToast(f.text, { error: true, detail: f.detail });
}
// actionSubject: how a toast names the session an action was for.
function actionSubject(id) {
  const s = (lastSessions || []).find((x) => x.id === id);
  return (s && (s.name || s.id)) || id;
}

// bringHomeNow: "Bring work home now". The request only starts the return (202);
// its result lands on the session's return state and noteReturns toasts it. A
// box/<branch> the host has moved on (notHomeNotFF) is named first: Overwrite sends
// those names, the only ones the server overwrites; Keep brings the rest home and
// leaves them; Cancel sends nothing. A branch this does not know about stays not
// home (the server only fast-forwards it), so it is asked about at the next press.
async function bringHomeNow(s) {
  const notFF = notHomeNotFF(s, profiles.find((p) => p.name === s.agent));
  let overwrite = null;
  if (notFF.length) {
    const outcome = await askChoice(notHomeOverwriteAsk(notFF));
    if (outcome === "cancel") return;
    if (outcome === "confirm") overwrite = { overwrite: notFF };
  }
  const res = await postSessionAction(s.id, "bring-home", ACTION_TIMEOUT_MS, overwrite);
  if (res.timedOut) { showActionTimeout("bring work home from " + actionSubject(s.id), res); return; }
  if (!res.ok) {
    let msg = "";
    try { msg = ((await res.json()) || {}).error || ""; } catch (_) {}
    showToast(msg ? "Bring work home failed: " + msg : actionFailText("bringhome", res.status), { error: true });
    return;
  }
  // The request answers 202 at once, so a pending toast would never show.
  showToast("Bringing work home…");
}

// sessionWorkHome: the "work comes home" suffix for a clone session's line. The
// profile is looked up by the session's agent; with none found there is no
// suffix (workHomeSuffix of a bare clone_of would wrongly say auto-return is off).
function sessionWorkHome(s) {
  const p = profiles.find((x) => x.name === s.agent);
  return p ? workHomeSuffix(p, !!(s.clone && s.clone.push_repo)) : "";
}

// toastReturnSuffix: the spawn toast's tail for the return that ran before the
// spawn. "" when it has nothing to say. A not-home set already announced stays out of it (#424), and one it announces is
// marked seen, so the profile load and the next return stay silent for that set.
function toastReturnSuffix(s) {
  const ret = s.clone && s.clone.return;
  const stored = notHomeSeenRead();
  const t = returnToastText(s.agent, ret, false, new Set(stored || []));
  const sig = notHomeAnnounceSig(s.agent, ret);
  // With no stored list there is nothing to add to: the next load seeds it whole.
  if (sig && stored && !stored.includes(sig)) notHomeSeenWrite(stored.concat(sig));
  return t ? " \u00b7 " + t : "";
}

// toastHostReturnSuffix: the Host spawn toast's tail: what bringing home the
// clones of this folder's repo said before the session started (profile names
// are text in the toast, never markup). "" when it has nothing to say.
function toastHostReturnSuffix(s) {
  const t = hostReturnToast(s.host_return, new Set(notHomeSeenRead() || []));
  return t ? " \u00b7 " + t : "";
}

// toastKeptSuffix: the boxed spawn toast's tail when this spawn's profile now keeps folders it did not
// before (paths are text in the toast, never markup). "" when there are none.
function toastKeptSuffix(s) {
  const t = keptToastPart(s.kept_new);
  return t ? " \u00b7 " + t : "";
}

// sessionNotHomeLine: the clone session row's not-home line ("1 branch not home ·
// 3 files not committed"), or "" for none.
function sessionNotHomeLine(s) {
  return sessionNotHome(s, profiles.find((x) => x.name === s.agent));
}

// notHomeRowLine: the session row's own line for work not home (#424), or null for none. A button, like handbackLine: it opens the
// home of this state (safetyhome.js), not the terminal. The caller leaves a nested shell out. The title keeps one line per
// branch (the reasons); every string is text.
function notHomeRowLine(s) {
  const text = sessionNotHomeLine(s);
  if (!text) return null;
  const why = notHomeTitle(sessionNotHomeState(s, profiles.find((x) => x.name === s.agent)));
  return safetyHomeLink(text, "nothome", { profile: s.agent }, { cls: "sub nh-line", title: (why ? why + "\n" : "") + shHomeTitle() });
}

// markHostNotHomeSeen: the Host spawn toast just announced these clones' not-home
// sets, so the next profile load must not toast them again. With no stored list
// there is nothing to add to: the next load seeds it whole.
function markHostNotHomeSeen(hostReturn) {
  const sigs = notHomeHostSigs(hostReturn);
  const stored = sigs.length ? notHomeSeenRead() : null;
  if (stored) notHomeSeenWrite(stored.concat(sigs.filter((x) => !stored.includes(x))));
}

// What the last sessions poll showed, for returnNews: seen is null until the
// first poll after boot, which seeds it silently (returns that finished before
// the page opened are not news).
let returnsSeen = null;
let returnsCloneIds = [];
// noteReturns: the sessions poll's return handling, a thin caller of returnNews.
function noteReturns(sessions) {
  const n = returnNews(returnsSeen, returnsCloneIds, sessions, new Set(notHomeSeenRead() || []));
  returnsSeen = n.seen;
  returnsCloneIds = n.cloneIds;
  n.toasts.forEach((t, i) => {
    const ids = n.links[i] || [];
    const nh = n.nhLinks[i] || "";
    const mg = n.mergeLinks[i] || null;
    // Files flagged for review (#346): the toast opens the review; the pending list is read again for the sidebar entry.
    // One link per toast, in this order (#424): the flagged review, then the review a merge refusal's reason is in, then the
    // home of work not home when the toast carries a not-home count.
    if (ids.length) handbackToast(t, ids);
    else if (mg) showToast(t, { link: { label: "Review", run: () => openSafetyHome(mg.state, mg.ctx) } });
    else if (nh) showToast(t, { link: { label: "Open", run: () => openSafetyHome("nothome", { profile: nh }) } });
    else showToast(t);
  });
  if (n.links.some((l) => l.length)) handbackRefresh();
  // A new in-place hand-back note (#346) changes the profile badge's count, like a clone's return does.
  const inPlaceNew = handbackOnSessions(sessions);
  // With no stored list there is nothing to add to: the next load seeds it whole.
  const stored = n.sigs.length ? notHomeSeenRead() : null;
  if (stored) notHomeSeenWrite(stored.concat(n.sigs.filter((x) => !stored.includes(x))));
  if (n.refetch || inPlaceNew) refreshProfilesQuiet();
}

// refreshProfilesQuiet: the background profile refresh (a return landed, a clone
// session ended). Unlike loadProfiles it repaints only what shows not-home state:
// loadProfiles rebuilds the profile segment and the option controls from profile
// defaults, which would reset a New-session dialog the user is editing.
let quietProfilesSeq = 0;
async function refreshProfilesQuiet() {
  const seq = ++quietProfilesSeq;
  let got;
  try { got = await api("/api/profiles", { signal: deadlineSignal(5000) }); } catch (_) { return; }
  if (seq !== quietProfilesSeq || !Array.isArray(got)) return;
  profiles = got;
  profilesLoaded = true;
  if (globalThis.spawnResume) syncSpawnGate(); // its project may be gone, or not run there any more
  notHomeToasts();
  renderProfileList();
  renderSpawnPlist(); // the desktop dialog's profile list only: keeps its search box
  syncSpawnCopyLine();
  if (selectedProfile) renderPfNotHome(selectedProfile);
  if (typeof chProfiles === "function") chProfiles(); // the Came home page's Not home cards
}

// The not-home signatures already announced, kept across reloads. Storage can be
// absent or full: every access is guarded, and "no list" seeds silently.
const NOT_HOME_SEEN_KEY = "ab.notHomeSeen";
function notHomeSeenRead() {
  try {
    const v = JSON.parse(localStorage.getItem(NOT_HOME_SEEN_KEY) || "null");
    return Array.isArray(v) ? v.filter((x) => typeof x === "string") : null;
  } catch (_) { return null; }
}
function notHomeSeenWrite(list) {
  try { localStorage.setItem(NOT_HOME_SEEN_KEY, JSON.stringify(list)); } catch (_) {}
}
// notHomeToasts: after each profile load, one toast per profile whose last
// return left branches behind and was not announced yet.
function notHomeToasts() {
  const seen = notHomeSeenRead();
  const news = notHomeNews(seen || [], profiles);
  // First load with nothing stored (or no storage) only records what is there.
  // The toast's link opens a merge refusal's review panel, else the home of work not home (#424).
  if (seen !== null) {
    news.toasts.forEach((t, i) => {
      const profile = news.profiles[i] || "";
      const mg = news.merges[i] || null;
      if (mg) showToast(t, { link: { label: "Review", run: () => openSafetyHome(mg.state, mg.ctx) } });
      else if (profile) showToast(t, { link: { label: "Open", run: () => openSafetyHome("nothome", { profile }) } });
      else showToast(t);
    });
  }
  notHomeSeenWrite(news.seen);
}

// interruptSession: no confirmation (spec §2.4) — it only stops work.
async function interruptSession(id) {
  const res = await postSessionAction(id, "interrupt");
  if (res.timedOut) { showActionTimeout("interrupt " + actionSubject(id), res); return; }
  if (!res.ok) showToast(actionFailText("interrupt", res.status), { error: true });
}

// restartSession replaces an ended session with a new one from the same spec;
// its tab is swapped for the new session's.
//
// trigger: the control that was clicked, when one stays on screen (the pane's
// Restart button). It shows the wait itself ("Restarting…"); without one
// (palette, sidebar menu) a toast does, after the pending delay, and an error
// toast replaces it.
async function restartSession(s, trigger, action) {
  if (trigger) return withPending(trigger, "Restarting…", () => restartSessionRun(s, action));
  const done = pendingToast("Restarting " + (s.name || s.id) + "…");
  try {
    return await restartSessionRun(s, action);
  } finally {
    done();
  }
}

// restartNeedsCopy: the restart of a session in a git folder was refused (needs_copy). The conversion dialog; when the profile holds
// its copy (or the dialog made a new profile for it, r.profile), the same agent, name, options and account start there as a new
// session (an ended in-place session cannot come back).
async function restartNeedsCopy(s, refusal) {
  const prof = profiles.find((x) => x.name === s.agent);
  const r = await copyDialogRun(refusal, { profileName: s.agent, profile: prof, home: window.HOME_DIR || "", hostOk: false });
  if (!r || r.host) return;
  const target = r.profile || s.agent;
  const known = profiles.find((x) => x.name === target);
  let options = s.options || {};
  let account = s.account || "";
  let note = "";
  if (target !== s.agent) {
    // R29 (#414): the start runs another project than the old session's. Its options and account pass the widening rule against
    // that project; what would widen it is left out of the request, so the project's own value applies (an omitted option key and an
    // absent account are the project's own), and the toast names it. A project the page does not list cannot be ranked against, and the
    // old project's settings are no stand-in for it: nothing is carried then (it fails closed), and no note is shown, since nothing was compared.
    // The note of a compared start follows a start that worked.
    if (known) {
      const plan = spawnTouchedPlan(options, account, known, accountsCache);
      options = plan.options;
      account = plan.account || "";
      note = spawnTouchedNote(target, plan.dropped);
    } else {
      options = {};
      account = "";
    }
  }
  // A project this call's dialog made (r.created) is deleted again when its start fails, as New session does (spawnUndoMade): on a
  // decline (null: nothing started) or when CuliBox itself refused with its JSON reason (cdRollbackOK). Any other failure may have
  // started the session, and its project stays, since Restart needs it. A project that existed before is never deleted.
  const made = r.created === true && r.profile ? { name: r.profile, rev: r.rev } : null;
  const undoMade = async (err) => {
    if (made && (err === null || cdRollbackOK(err)) && (await cdRollback(made))) refreshProfilesQuiet();
  };
  try {
    const started = await spawnSession(spawnPayload({
      agent: target, name: s.name, cwd: r.dir, options, runtime: "box", clone: true, account, profile: known,
    }));
    if (started && note) showToast(note);
    if (!started) await undoMade(null);
  } catch (e) {
    await undoMade(e);
    showToast("Start failed: " + e.message, { error: true });
  }
}

// restartSessionRun: action is "restart", or "use-saved-token" (claudelogin.js) for a session that still runs: the server ends it first,
// or "update-agent" for an idle one with an older agent. The refusals of both are sentences. Answers the new session, undefined when there is none.
async function restartSessionRun(s, action = "restart") {
  endedMark(endedByMe, s.id, Date.now()); // the old session leaves on purpose
  const typingAt = keysHeld();
  let res;
  try { res = await postSessionAction(s.id, action, ACTION_SLOW_TIMEOUT_MS); }
  catch (e) { endedByMe.delete(s.id); throw e; }
  if (res.timedOut) {
    // No answer: the restart may still happen, and the next poll shows it. Nothing here claims it did not, so the
    // ended-by-me mark stays (it expires by itself): the old session's exit must not notify "Ended" when the server finishes.
    showActionTimeout("restart " + (s.name || s.id), res);
    await refreshSessions();
    return;
  }
  if (!res.ok) {
    endedByMe.delete(s.id);
    let msg = "", code = "", body = {};
    try { body = (await res.json()) || {}; msg = body.error || ""; code = body.code || ""; } catch (_) {}
    // A git folder boxes only as a private copy (#371): the conversion dialog, then a new session in the copy.
    if (res.status === 400 && spawnRefusedNeedsCopy(res.status, code) && body.repo) {
      await restartNeedsCopy(s, body);
      await refreshSessions();
      return;
    }
    // 423 = the store is locked: its message names the way out, and the banner
    // (refreshStore) is where the passphrase goes. 503 store_unavailable = the
    // Keychain failed: its message names the fix, and there is nothing to type.
    // Desk (#397): not ready (desk_not_ready) or its guides could not be made (desk_guides): the server's sentence says which.
    // conversation_open, conversation_busy: an agent is on its conversation already; agent_left: one may still be.
    const named = (action !== "restart" || res.status === 400 || res.status === 423 || spawnRefusedUnavailable(res.status, code) || code.startsWith("conversation_") || code === "agent_left" || dkRestartNamed(res.status, code)) && msg;
    // A box refusal is said in the page's plain words (the same line the dialog shows); boxNextStep is the server's next step, when there is one.
    const shown = spawnRefusedBoxUnavailable(res.status, code) ? spawnBoxRefusalLine({ message: msg, metaLoaded, boxRuntime, boxUnavailableReason, boxDaemonReason, boxNextStep }) : msg;
    const toastOpts = { error: true };
    // A folder the box VM cannot see (a Mac only): the toast, on the desktop, opens Settings > VM folders with the refused folder
    // in the add card, as the New session refusal's button does (#424). The phone ignores a toast link. A folder already listed
    // (shared read-only, or added and not applied) opens the list only: an add card would preselect a mode for it, and Add would
    // switch the user's share with no note (#424 host review).
    if (spawnRefusedNotShared(res.status, code) && globalThis.vmFoldersOn === true) {
      const listed = body.read_only === true || body.pending === true;
      toastOpts.link = { label: "Share this folder…", run: () => openSafetyHome("vmfolder", listed ? { path: "" } : { path: body.path || "", mode: spawnShareMode(body) }) };
    }
    // Its conversation runs in another session here: the link goes there, in the word Past sessions uses.
    if (code === "conversation_open" && body.session_id) toastOpts.link = { label: "Open", run: () => psGoTo(body.session_id, { title: s.name }) };
    if (code === "agent_left" && body.session_id && body.session_id !== s.id) toastOpts.link = { label: PS_LEFT_LINK, run: () => psGoTo(body.session_id, { title: s.name }) };
    // The server's next step (#425), desktop: the toast's one link (Try again, End N sessions…, Set up box…, How to turn it back on, Copy,
    // Report it…). restart_serve has no link: the config banner's restart words end the sentence. An existing link (Share this folder…) wins.
    let toastMsg = shown;
    if (named && res.status === 400) {
      if (spawnNextKind(body) === "restart_serve") toastMsg = spawnRestartRefusalLine(shown, await spawnRestartCommand());
      const ctl = spawnNextControl(body);
      if (ctl && !toastOpts.link) {
        const deps = spawnNextDeps({ inDialog: false, inFlight: () => false, resubmit: () => { restartSession(s); } });
        toastOpts.link = ctl.act === "link" ? { label: ctl.label, run: () => window.open(ctl.href, "_blank", "noopener,noreferrer") } : { label: ctl.label, run: () => spawnNextRun(ctl, deps) };
      }
    }
    // Its folder is closed until write credentials expire (#495): nothing failed and there is nothing to do.
    const opens = code === "workspace_held" ? opensAtWords(body.reopen_at, Date.now()) : "";
    if (opens) showToast((s.name || s.id) + " " + opens + " by itself. Until then its folder is closed: AWS write credentials given out earlier may still be valid.");
    // Refused before anything was ended: the agent works, or runs the installed version by now. With a code it is the start that failed.
    else if (action === "update-agent" && res.status === 409 && !code && msg) showToast(msg.charAt(0).toUpperCase() + msg.slice(1), { warn: true });
    else showToast(named ? "Restart failed: " + toastMsg : actionFailText("restart", res.status), toastOpts);
    if (res.status === 423) refreshStore();
    await refreshSessions();
    return;
  }
  restartedByMe.add(s.id); // the mark ends when a poll sees this id live again
  const ns = await res.json();
  const old = terminalTabFor(s.id);
  let at = typingAt(old && old.el);
  seatTook(ns); // its tab, its dock and all that was kept for it go on with the new one, in their place (sessionseat.js); or a poll was first
  const tab = terminalTabFor(ns.id);
  if (tab && tab.status() === "taken over") tab.retryNow(); // another page had the old one; the new one was asked for here
  await refreshSessions();
  if (typeof tabsRetake === "function") tabsRetake(ns);
  at = typingAt(tab && tab.el) || at;
  if (!tab || !showAsIs(tab)) openTerminal(ns.id, ns.name);
  keysBack(at);
  const note = restartNotice(ns);
  if (note) showToast(note);
  // A line the server wants said once at start (Desk's guides could not be refreshed), as a fresh spawn says it (spawnSession).
  if (action === "update-agent") showToast((ns.name || ns.id) + " restarted on the installed version, in the same conversation.");
  if (ns.start_notice) showToast(ns.start_notice, { warn: true });
  return ns;
}

// setRepliesFromMenu flips the reply opt-in from the menu or the palette.
async function setRepliesFromMenu(id, want) {
  if (!(await postReplyable(id, want))) {
    showToast("Could not change the reply setting", { error: true });
    return;
  }
  await refreshSessions();
}

// buildReplyComposer builds the one-line reply field + Send button + status
// caption shared by the sidebar peek panel (togglePeek) and the desktop
// needs-you card (renderNeedsBody) — one place for draft-restore, the
// replyFocused guard, the send gate and the in-flight latch, instead of two
// near-identical copies.
//
// `opts.replyable(cur)` and `opts.pending(cur)` are read at gate time, not once
// at build time, because the two callers know these differently: togglePeek's
// panel has a live checkbox and its own /peek fetch's `pending`; the card has
// neither and reads `cur.replyable` / `cur.need === "ask"` off `cur`, the poll's
// live copy of the session (not the one the composer was built with). `opts.onGate(closed)` lets a caller keep its own
// extra controls (togglePeek's quick-reply buttons) in step with the same
// `closed` value. `opts.ariaLabel` names the field for the card, which has no
// visible "Reply to <session>" context the way the peek panel's row does.
// `opts.afterSend()` runs once a send settles (success or failure), after the
// shared refresh(): togglePeek needs nothing extra, the card forces its own
// re-render because its controls are not otherwise repainted by the poll.
//
// Returns { form, why, refresh, send } — `send(text)` is exposed so a caller
// can reuse the exact same validate/latch/refresh path for other controls
// (togglePeek's three quick-reply digits) instead of re-deriving it.
function buildReplyComposer(s, opts) {
  const o = opts || {};
  const form = document.createElement("div");
  form.className = "rep";
  const input = document.createElement("input");
  input.type = "text";
  input.className = "fld";
  input.placeholder = "Reply (one line)";
  if (o.ariaLabel) input.setAttribute("aria-label", o.ariaLabel);
  const send = document.createElement("button");
  send.type = "button";
  send.className = "btn pri";
  send.textContent = "send";
  form.append(input, send);
  const why = document.createElement("span");
  why.className = "peek-why";

  // Restore an in-progress draft's TEXT across the poll re-render that just
  // rebuilt this input from scratch. This only matters when the input is not
  // currently focused — while it is, replyFocused (set just below) stops the
  // rebuild from happening in the first place. See replyDrafts' declaration
  // for why there is no matching focus/caret restore here.
  if (replyDrafts.has(s.id)) input.value = replyDrafts.get(s.id);
  input.oninput = () => { replyDrafts.set(s.id, input.value); };
  // See replyFocused's declaration: this is what keeps the background poll
  // from tearing this input out from under an in-progress keystroke.
  input.onfocus = () => { replyFocused = true; };
  input.onblur = () => { replyFocused = false; };

  // The in-flight latch is pendingSends (module-level, see its declaration) —
  // not a local `sending` here — because this composer's own closure can be
  // torn down and rebuilt by the 3s poll while a send is still outstanding.
  // refresh() writes the disabled flags from the gate every time it runs, so
  // anything set behind its back is undone by the next call.
  let flashTimer = null;
  const refresh = () => {
    // The poll's live copy, not the one this composer was built with: it can
    // outlive several polls (an opt-in, reply_ready turning true).
    const cur = lastSessions.find((x) => x.id === s.id) || s;
    const st = sendState({
      replyable: o.replyable ? o.replyable(cur) : cur.replyable,
      activity: cur.activity,
      pending: o.pending ? o.pending(cur) : false,
      need: cur.need,
      reply_ready: cur.reply_ready,
    });
    const closed = !st.enabled || pendingSends.has(s.id);
    // Three things move together, deliberately. The dimmed look says closed,
    // the caption says why, and the real disabled attribute makes it true —
    // a control that looks closed but still takes a keystroke is a control
    // whose caption lies, and a keyboard user is the one who finds out.
    send.disabled = closed;
    input.disabled = closed;
    send.classList.toggle("off", closed);
    input.classList.toggle("off", closed);
    // What the last send left (replyFlash) outranks the gate's reason until it
    // runs out: a refresh that overwrote it would hide "Sent" at once, and the
    // failure the operator most needs to read right after a refused send.
    const flash = replyFlash.get(s.id);
    const live = !!flash && flash.until > Date.now();
    if (flash && !live) replyFlash.delete(s.id);
    why.textContent = live ? flash.text : st.reason;
    clearTimeout(flashTimer);
    flashTimer = live ? setTimeout(refresh, flash.until - Date.now()) : null;
    if (o.onGate) o.onGate(closed);
    return st;
  };

  // sendText is shared by the composer's own Send button and, for togglePeek,
  // the three quick-reply digit buttons: one send path, one error mapping,
  // one refresh(). The POST + the 403/409/410/400 mapping live once in the
  // top-level sendReplyFor; this adds what is specific to a one-line
  // composer: the text-validation error shown before a request is even made,
  // the in-flight latch, and clearing the field/draft on success.
  async function sendText(text) {
    if (pendingSends.has(s.id)) return; // a second tap while the first is still in flight
    const err = replyTextError(text);
    if (err) {
      why.textContent = err === "empty" ? "Type something first."
        : err === "newline" ? "One line only — newlines are not sent."
        : "That text contains control characters and was not sent.";
      return;
    }
    replyFlash.delete(s.id);
    pendingSends.add(s.id);
    refresh();
    try {
      // The button says "Sending…" if the request takes a moment (F65); the
      // outcome is the line under the field (replyFlash), so no "Sent" toast.
      const ok = await withPending(send, "Sending…", () =>
        sendReplyFor(s, text, (msg) => { replyFlash.set(s.id, { text: msg, until: Date.now() + REPLY_ERROR_MS }); }, { quiet: true }));
      if (ok) {
        input.value = "";
        replyDrafts.delete(s.id); // sent — nothing left to restore
        replyFlash.set(s.id, { text: "Sent", until: Date.now() + REPLY_SENT_MS });
      }
    } finally {
      // Runs whether the send succeeded, was rejected, or threw — including
      // when the session has since left the list — so the latch never
      // outlives the request that set it.
      pendingSends.delete(s.id);
      refresh();
      // Disabling the field above (inside refresh(), while pendingSends still
      // held this id) already blurs it in a real browser, which clears this
      // through the field's own onblur — but that is indirect enough that it
      // is worth stating outright rather than relying on it: a send must
      // never leave the poll thinking a gone or re-rendered field is still
      // focused and holding the list rebuild back.
      replyFocused = false;
      if (o.afterSend) o.afterSend();
    }
  }

  send.onclick = () => sendText(input.value);
  if (o.submitOnEnter) {
    input.onkeydown = (e) => {
      // An IME (composing Vietnamese, CJK, …) commits its candidate with
      // Enter too — without this guard that keystroke both confirms the
      // candidate AND sends the still-mid-composition text. keyCode 229 is
      // the historical Safari/older-browser signal; isComposing is the
      // modern one, kept together since one browser is missing per source.
      if (e.isComposing || e.keyCode === 229) return;
      if (e.key === "Enter") { e.preventDefault(); sendText(input.value); }
    };
  }
  return { form, why, refresh, send: sendText };
}

// togglePeek expands or collapses the answer block under a session row. The
// fetch happens on expand only — the listing carries just the one-line
// summary. The block is a sibling `<li class="peek">`, not a set of children
// inside the row, so collapsing is a single removal.
async function togglePeek(li, s) {
  const open = peekRowFor(li);
  if (open) {
    open.remove();
    openPeekId = null;
    lastPeek = null;
    replyFocused = false; // defensive: the input is gone, so nothing should stay guarded
    return;
  }
  openPeekId = s.id;
  const peek = document.createElement("li");
  // The block is rendered for every claude session, so it only wears the amber
  // when the row does. Same condition rowClasses uses for the row's own "needs
  // you" class: yellow means an agent is waiting on you and nothing else.
  peek.className = needsYou(s) ? "peek needs" : "peek";
  li.after(peek);

  const body = document.createElement("div");
  body.className = "peektxt muted";
  if (lastPeek && lastPeek.id === s.id) {
    body.textContent = lastPeek.text;
    body.classList.toggle("muted", lastPeek.muted);
    li.dataset.peekPending = lastPeek.pending ? "1" : "";
  } else {
    body.textContent = "Loading…";
  }
  peek.appendChild(body);
  syncMaskHint(body, body.textContent);
  let status = 0;
  let payload = null;
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/peek");
    status = res.status;
    if (status === 200) payload = await res.json();
  } catch (_) {
    status = 0;
  }
  if (!li.isConnected || openPeekId !== s.id || !peek.isConnected) return; // a poll re-rendered the row
  const st = peekState(!!s.claude, status, payload);
  body.textContent = st.text;
  body.classList.toggle("muted", st.kind !== "text");
  syncMaskHint(body, st.text);
  li.dataset.peekPending = payload && payload.pending ? "1" : "";
  lastPeek = { id: s.id, text: st.text, muted: st.kind !== "text", pending: !!(payload && payload.pending) };

  // Replies off (server kill-switch, /api/meta): the panel is the text only. The
  // opt-in, the quick replies and the field are not built, so there is no hidden
  // focusable input and nothing for replyFocused to guard.
  if (globalThis.repliesEnabled !== true) return;

  // Quick replies. A waiting agent is almost always on a numbered prompt, and
  // the whole point of answering from the rail is not having to open a pane to
  // type one character. Each button sends its own digit and nothing else.
  const qk = document.createElement("div");
  qk.className = "qk";
  for (const [digit, word] of [["1", "yes"], ["2", "always"], ["3", "no"]]) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn";
    b.textContent = digit + " " + word;
    b.title = "Send " + digit;
    b.onclick = () => composer.send(digit);
    qk.appendChild(b);
  }
  peek.appendChild(qk);

  // Opt-in toggle. Named in full, never a glyph: this grants a session the
  // ability to be driven from the sidebar without opening it. It has no
  // counterpart in the design — see the stylesheet comment above its rule —
  // and is kept because it is the only control that grants or revokes a
  // session's reply permission; without it the composer would be permanently
  // closed with no way to open it.
  const optin = document.createElement("label");
  optin.className = "peek-optin";
  const cb = document.createElement("input");
  cb.type = "checkbox";
  cb.checked = !!s.replyable;
  const optinText = document.createElement("span");
  optinText.textContent = "Allow replies from here";
  optin.append(cb, optinText);
  peek.appendChild(optin);

  // The inline composer itself (field + send + why) is shared with the
  // desktop needs-you card via buildReplyComposer — see its own comment.
  // `onGate` keeps the three quick-reply buttons above in the same
  // enabled/disabled state as the field: they are what an operator taps
  // fast, and a double-tapped "2" answers two different questions on a
  // numbered prompt (the server does not dedupe).
  const composer = buildReplyComposer(s, {
    replyable: () => cb.checked,
    pending: () => li.dataset.peekPending === "1" || s.need === "ask",
    onGate: (closed) => {
      for (const b of qk.querySelectorAll(".btn")) {
        b.disabled = closed;
        b.classList.toggle("off", closed);
      }
    },
  });
  peek.append(composer.form, composer.why);
  composer.refresh();

  cb.onchange = async () => {
    const want = cb.checked;
    if (await postReplyable(s.id, want)) {
      s.replyable = want;
      // The server's reply_ready moves with replyable: fetch the list now, so
      // composer.refresh() (which reads the live copy) sees it at once.
      await refreshSessions();
    } else {
      cb.checked = !want; // the server is the truth; put the box back
      showToast("Could not change the reply setting", { error: true });
    }
    composer.refresh();
  };
}

// toggleCardPeek expands or collapses a desktop needs-you card's text block in
// place — the card's counterpart to togglePeek's sidebar answer block, for
// exactly the sessions an operator is about to answer. Collapsing is
// immediate (local state only); expanding fetches the same `/peek` endpoint
// togglePeek uses and shows the full text via textContent, never innerHTML.
// The rebuild that shows "Loading…" happens through the normal rowSig path
// (cardExpanded is part of rowLocal), so this only needs to patch the fetched
// text into the DOM once it lands — the row itself is not torn down again in
// between (rowSig does not change a second time) so the node this looked up
// is still the right one to write into, guarded by cardExpanded staying set.
async function toggleCardPeek(s) {
  if (cardExpanded.has(s.id)) {
    cardExpanded.delete(s.id);
    cardPeekCache.delete(s.id);
    cardAskSeen.delete(s.id);
    cells.forEach((c) => c.syncNeeds()); // the desktop strip collapses at once
    await refreshSessions();
    return;
  }
  cardExpanded.add(s.id);
  cardAskSeen.set(s.id, s.ask_full || ""); // what the operator is about to read
  cells.forEach((c) => c.syncNeeds()); // the desktop strip, showing "Loading…"
  await refreshSessions(); // rebuilds the card now, showing "Loading…"
  let status = 0;
  let payload = null;
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/peek");
    status = res.status;
    if (status === 200) payload = await res.json();
  } catch (_) {
    status = 0;
  }
  if (!cardExpanded.has(s.id)) return; // collapsed again while the fetch was in flight
  const st = peekState(!!s.claude, status, payload);
  cardPeekCache.set(s.id, { text: st.text, muted: st.kind !== "text" });
  // The desktop ask strip draws the cached text; it repaints on the cache
  // arriving (its key reads cardPeekCache), not on the sidebar row.
  cells.forEach((c) => c.syncNeeds());
  const li = sessionRowFor(s.id);
  const txt = li && li.querySelector(".nbody .peektxt");
  if (!txt) return; // the row moved on (e.g. stopped waiting) before this landed
  txt.textContent = st.text;
  txt.classList.toggle("muted", st.kind !== "text");
  syncMaskHint(txt, st.text);
}

// usageOf(tab) → the usage object for an already-resolved terminal tab, or
// null. Shared by renderSession (paints the context-% badge) and rowLocal
// (feeds rowSig into reconcileRows) so the two never compute usage two
// different ways. Takes the tab, not a session id: both callers already have
// to resolve terminalTabFor(s.id) for their own other purpose (the elsewhere
// badge / heldHere), and a second sid-keyed lookup here would scan cells×tabs
// twice per session per poll for no reason.
function usageOf(tab) {
  return tab && typeof tab.usage === "function" ? tab.usage() : null;
}

// renderSession: the one session row, the desktop sidebar's compact row (dot or logo, name, one chip, ⋯, one
// sub-line). opts.phone: the same row on a phone (paintCompactRow adds the account chip and opens the touch action
// sheet). The needs-you card is not a row: the ask strip over the pane carries it, and the phone's reply path is the
// reply sheet.
function renderSession(s, opts) {
  const phone = !!(opts && opts.phone);
  const li = document.createElement("li");
  // rowClasses decides the state; this function only paints it. Selected and
  // needs-you are separate axes and a row can carry both.
  const cls = rowClasses(s, { selectedId: selectedSessionId(), killing: killing.has(s.id) });
  // The row says "needs you" with its amber sub-line, not the row tint.
  li.className = cls.filter((c) => c !== "needs").concat("drow").join(" ");
  li.dataset.sid = s.id;
  li.title = s.id; // tiebreaker when two labels match

  // The row's dot is deskDot (a finished turn is neutral, F21-B), on a phone too. takenOver: another tab of this
  // browser took the session over, a fact only this page's terminal tab knows;
  // the row's dot and sub-line say so in the shared connection words (F55).
  const tab = terminalTabFor(s.id);
  const takenOver = !!tab && tab.status() === "taken over";
  const act = deskDot(s, { takenOver });
  // Someone else is holding this session from another browser. It rides ON the
  // activity dot as an outline rather than as a second marker: the row has one
  // status light, and a second square beside it read as a second state.
  const elsewhere = attachedElsewhere(s, !!tab && tab.status() === "connected");
  // A taken-over row keeps the outline (another tab holds the session) but its
  // tooltip is the connection word alone: "open in another tab" already says who.
  const viewed = elsewhere && !takenOver;
  // What runs here, as a logo before the name. The logo carries the state (#377).
  const ak = deskKindEl(s, { dot: act, watching: elsewhere, viewed });
  // A row with a logo has no dot; a row without one (profiles not loaded, a renamed profile) keeps its dot, so a row
  // never loses its state.
  if (!ak) {
    const adot = document.createElement("span");
    adot.className = act.cls;
    if (elsewhere) adot.classList.add("watching");
    // An open write window rings the dot in red (the kit's .dot.is-elevated, digest M6.4). Where
    // "viewed elsewhere" also holds, desktop.css draws both rings.
    if (sessionElevated(s, Date.now())) adot.classList.add("is-elevated");
    const viewedAria = DESK_VIEWED_ARIA.slice(2);
    const label = viewed
      ? (act.title ? act.title + DESK_VIEWED_ARIA
                   : viewedAria.charAt(0).toUpperCase() + viewedAria.slice(1))
      : act.title;
    if (label) {
      adot.title = viewed
        ? DESK_VIEWED_TITLE
        : act.title;
      adot.setAttribute("role", "img");
      adot.setAttribute("aria-label", label);
    }
    li.appendChild(adot);
  }

  const grow = document.createElement("div");
  grow.className = "grow";
  const sname = document.createElement("div");
  sname.className = "sname";
  // A real button, not a span with a click handler: this is the control that
  // opens the session, so it has to be reachable from the keyboard and carry
  // the app's one focus ring without any extra wiring.
  const nm = document.createElement("button");
  nm.type = "button";
  nm.className = "nm";
  // A companion shell listed under its parent reads "↳ shell N".
  const nested = isNestedShell(s, lastSessions);
  nm.textContent = nested ? shellLabel(s, lastSessions) : (s.name || s.id);
  if (ak) sname.appendChild(ak);
  // The desktop row of an agent also says "finished since you looked" and how old its state is (rowseen.js). A
  // nested shell has neither, and the phone's row is unchanged.
  const marked = !phone && !nested && !killing.has(s.id) && typeof rowSeenWrap === "function";
  sname.appendChild(marked ? rowSeenWrap(nm) : nm);
  grow.appendChild(sname);
  if (nested) {
    li.classList.add("nested");
    const arrow = document.createElement("span");
    arrow.className = "nest-arrow";
    arrow.setAttribute("aria-hidden", "true");
    arrow.append(uiIcon(ICON_ROW.nested, { size: 12 })); // ↳ as the corner-down-right glyph (#168)
    li.insertBefore(arrow, li.firstChild);
  }

  li.appendChild(grow);

  if (killing.has(s.id)) {
    const st = document.createElement("span");
    st.className = "bdg";
    st.textContent = "ending…";
    sname.appendChild(st);
    return li;
  }

  // A nested shell is revealed beside its parent (docked), not opened as a pane.
  nm.onclick = () => sessionRowAction(s, nested);
  nm.ondblclick = (e) => { e.stopPropagation(); startRename(li, nm, s); };

  paintCompactRow(li, sname, grow, s, { takenOver }, phone);
  if (marked) rowSeenPaint(li, s, Date.now());
  return li;
}

// deskKindEl: the glyph before a row's name, from deskRowKind: the terminal for a plain-shell
// profile, the Claude mark for a Claude session; null when neither (profiles not loaded yet, or the profile
// was deleted or renamed and the session is not a Claude one).
function deskKindEl(s, opts) {
  const k = deskRowKind(s, profiles.find((p) => p.name === s.agent));
  if (!k) return null;
  const ak = document.createElement("span");
  ak.className = "ak";
  ak.title = k.title;
  if (opts && opts.dot) {
    // The logo carries the state the dot used to (#377): the kind and the state as classes for desktop.css, the
    // words as the tooltip and the accessible name. watching: someone views this session elsewhere (a ring).
    ak.className = "ak ak-" + k.kind + " ak-" + deskLogoState(opts.dot) + (opts.watching ? " ak-watching" : "");
    const lab = deskLogoLabel(k.title, opts.dot, !!opts.viewed);
    ak.title = lab.title;
    ak.setAttribute("role", "img");
    ak.setAttribute("aria-label", lab.aria);
  }
  ak.append(uiIcon(k.kind === "claude" ? ICON_LOCKED["agent-claude"] : ICON_LOCKED.shell, { size: 13 }));
  return ak;
}

// deskChipIcon: the 11px glyph in a tier chip ("box", "clone" or "host").
function deskChipIcon(name) {
  return uiIcon(ICON_LOCKED["tier-" + name], { size: 11, cls: "tchip-i" });
}

// rowChipEls: the chips on a row's name line. ONE chip (rowChip) carries the tier or the open write window; the
// account and AWS binding are in the row's tooltip instead of further chips, so a row never grows a second line of
// badges. On a phone (no hover for a tooltip) the account gets a chip of its own after it (none for the default
// account). Shared by paintCompactRow and the phone's session header.
function rowChipEls(s, phone) {
  const nowMs = Date.now();
  const out = [];
  const chip = rowChip(s, nowMs, boxRuntime);
  if (chip) {
    const aws = awsBadge(s, nowMs);
    const c = document.createElement("span");
    c.className = "dchip " + chip.tone + (chip.icon ? " tchip" : "");
    if (chip.icon) c.append(deskChipIcon(chip.icon), document.createTextNode(chip.text));
    else c.textContent = chip.text;
    const tier = tierBadge(s, boxRuntime);
    c.title = chip.tone === "write" ? (aws ? aws.title : "AWS write window open") : chip.title || (tier ? tier.title : "");
    out.push(c);
  }
  const ab = phone ? acctBadge(s) : null;
  if (ab) {
    const a = document.createElement("span");
    a.className = "dchip acct";
    a.textContent = ab.text;
    a.title = ab.title;
    out.push(a);
  }
  return out;
}

// paintCompactRow adds the rest of a sidebar row: the chips (rowChipEls), the ⋯ button and the sub-line. conn is
// what only the page knows about the connection ({ takenOver }), for the sub-line's words. phone: the same row on a
// phone: the account chip, ⋯ opens the touch action sheet, only the guard warning of the resource lines (no CPU and
// memory numbers: the phone does not poll them). The hand-back line is on both: it opens the same review panel (#405).
function paintCompactRow(li, sname, grow, s, conn, phone) {
  const nowMs = Date.now();
  const facts = [s.id];
  const ab = acctBadge(s);
  if (ab) facts.push(ab.title);
  const aws = awsBadge(s, nowMs);
  if (aws) facts.push("AWS: " + aws.title);
  if (s.clone_of) facts.push(wmCopyLine(s.clone_of, window.HOME_DIR) + sessionWorkHome(s));
  // Work that has not come home: a line of its own under the sub-line (no chip: the row keeps one) and a line of the tooltip.
  const nhl = s.clone_of && !li.classList.contains("nested") ? notHomeRowLine(s) : null;
  if (nhl) facts.push(nhl.textContent);
  // What came home besides branches, and what did not (#459, #316): one line each, from the latest return. That is the
  // session's own s.return (after an agent turn, at exit, Bring work home now), else the spawn-time s.clone.return. A
  // later return that brought nothing shows none. Server and box strings: text only.
  const lastRet = s.return || (s.clone && s.clone.return);
  const hcl = s.clone_of && !li.classList.contains("nested") ? homeCopyLines(lastRet && lastRet.copied) : [];
  for (const l of hcl) facts.push(l.text);
  li.title = facts.join("\n");
  // No per-session cost on the row (the M1 frames draw none; founder 2026-11-08): the pane
  // header's meta and Analytics show it.
  for (const c of rowChipEls(s, phone)) sname.appendChild(c);
  const kb = document.createElement("button");
  kb.type = "button";
  // The kit's ghost icon button, 24px (the frames' .row-menu); .kbtn keeps the reveal on hover.
  kb.className = "kbtn btn btn-ghost btn-icon btn-sm";
  // The ellipsis glyph (#168).
  kb.append(uiIcon(ICON_ACTION.more, { size: 14 }));
  kb.setAttribute("aria-label", "Session actions");
  kb.title = "Session actions";
  if (phone) {
    // The phone's ⋯ opens the touch action sheet, a dialog; the row has no menu state to show.
    kb.setAttribute("aria-haspopup", "dialog");
    kb.onclick = () => openActionsSheet(s);
  } else {
    kb.setAttribute("aria-haspopup", "menu");
    // The kit's disclosure state: expanded while this row's own menu is open (desktop.css shows it pressed).
    kb.setAttribute("aria-expanded", rowMenuOpenFor(s.id) ? "true" : "false");
    // No stopPropagation: the directory picker and the file tree's row menu both close on a bubble-phase document
    // click, so stopping this one left them open behind the menu. Letting it through is safe: openSessionMenu has
    // already recorded this button as the menu's anchor by the time the document listener runs, and that listener
    // ignores a click on the anchor.
    kb.onclick = () => openSessionMenu(kb, s);
  }
  sname.appendChild(kb); // on the name line, after the chip
  // A nested shell has no sub-line: it has no summary and no ask to show.
  const sub = li.classList.contains("nested") ? { text: "" } : rowSubline(s, conn);
  if (sub.text) {
    const d = document.createElement("div");
    d.className = sub.amber ? "sub amber" : "sub";
    if (sub.mono) {
      // An ask: "Asks to run" and the tool call after it, the call in mono (machine text, frame m1-1).
      const m = document.createElement("span");
      m.className = "mono";
      m.textContent = sub.mono;
      d.append(sub.lead, m);
    } else d.textContent = sub.text;
    // A stopped row's help (or why its reopen failed) is the hover text, set as a title, never as markup.
    if (sub.title) d.title = sub.title;
    // The name button is the keyboard path; the sub-line is the same action for
    // a pointer (spec 7: it replaces the old summary-to-peek click). An SSO
    // sign-in line opens the session's Access view instead, where sign-in lives.
    d.onclick = () => { if (sub.view === "access" && openPaneView(s.id, "access")) return; openTerminal(s.id, s.name); };
    grow.appendChild(d);
  }
  // Reopen all found its conversation open in another session: the way there (desktop).
  if (!phone && s.stopped && !s.reopening && s.reopen_session_id) {
    const go = document.createElement("button");
    go.type = "button";
    go.className = "btn btn-ghost btn-sm sub nh-line";
    go.textContent = "Open";
    go.title = "Open the session that has this conversation";
    go.onclick = (e) => { e.stopPropagation(); psGoTo(s.reopen_session_id, { title: s.name }); };
    grow.appendChild(go);
  }
  // Work that has not come home (#424): its own line, whether or not the sub-line above is amber. It opens the home of that state (safetyhome.js).
  if (nhl) grow.appendChild(nhl);
  for (const l of hcl) {
    const d = document.createElement("div");
    d.className = "sub home-line";
    d.textContent = l.text;
    if (l.title) d.title = l.title;
    grow.appendChild(d);
  }
  // Its CPU and memory, then the box's memory-cap and OOM warnings (#130, resline.js). The phone keeps only the guard
  // warning (#400): it comes from the session record, so it needs no poll.
  if (typeof resRowEls === "function") grow.append(...(phone ? resRowEls(s, { guardOnly: true }) : resRowEls(s)));
  // Files this session handed back that are flagged for review (#346): one line under the rest, until reviewed.
  // The phone's row has it too: one tap opens the same panel (handbackview.js; phone.css sizes it).
  const hbl = li.classList.contains("nested") ? null : handbackLine(s);
  if (hbl) grow.appendChild(hbl);
  // A phone only: a branch this session brought home with files host tools run by themselves and no flagged note (#405).
  // The desktop reaches that list from What came home; the line is a second row's worth of text only where there is no such page.
  const hrl = phone && !li.classList.contains("nested") ? handbackHostRunLine(s) : null;
  if (hrl) grow.appendChild(hrl);
}

// renderDesktopEntry: what the desktop list renders for one item — a workspace
// group header, or a compact row for a session. A header is the repo's folder
// with a toggle (chevron, folder, name, count, and one dot per row while it is
// collapsed) and, when a row waits on you, the amber pip. Every string is text. phone: the rows are the phone's.
function renderDesktopEntry(it, phone) {
  if (it.header) {
    const h = document.createElement("li");
    h.className = "wsh";
    h.dataset.sid = it.id;
    h.title = it.path ? shortPath(it.path) : "outside a git repo";
    const tog = document.createElement("button");
    tog.className = "wtog";
    tog.setAttribute("type", "button");
    tog.setAttribute("aria-expanded", it.collapsed ? "false" : "true");
    tog.onclick = () => toggleWsGroup(it.key);
    const cv = document.createElement("span");
    cv.className = "wcv";
    cv.append(uiIcon(it.collapsed ? ICON_LOCKED.expand : ICON_LOCKED.collapse, { size: 12 }));
    const folder = uiIcon(ICON_LOCKED.folder, { size: 13, cls: "wf" });
    const name = document.createElement("span");
    name.className = "wname";
    name.textContent = it.label;
    const count = document.createElement("span");
    count.className = "wcount";
    count.textContent = String(it.count);
    tog.append(cv, folder, name, count);
    if (it.collapsed) {
      const dots = document.createElement("span");
      dots.className = "wdots";
      for (const cls of it.dots) {
        const d = document.createElement("span");
        d.className = cls + " wdot";
        dots.append(d);
      }
      tog.append(dots);
    }
    h.append(tog);
    if (it.waiting > 0) {
      const pip = document.createElement("span");
      pip.className = "wpip";
      pip.title = it.waiting + " waiting on you";
      const d = document.createElement("span");
      d.className = "dot waiting";
      pip.append(d, document.createTextNode(it.waiting + " waiting"));
      h.append(pip);
    }
    if (it.path !== "") {
      // The + only opens New session with this folder in the field (the user sees it before Start); it never spawns. The profile is
      // the folder's (deskGroupProfile: its newest session's, else the one whose folder it is), not the last spawn's anywhere.
      const plus = document.createElement("button");
      plus.className = "wplus";
      plus.setAttribute("type", "button");
      plus.title = "New session in " + shortPath(it.path);
      plus.setAttribute("aria-label", "New session in " + it.label);
      plus.append(uiIcon(ICON_LOCKED.new, { size: 13 }));
      plus.onclick = () => openSpawnDialog(deskGroupProfile(lastSessions, it.path, profiles, window.shellProfile || "") || null, { cwd: it.path, source: "group" });
      h.append(plus);
    }
    return h;
  }
  return renderSession(it.s, { compact: true, phone: !!phone });
}

// The collapsed workspace groups (their keys), kept in localStorage.
let deskWsCollapsed = wsCollapsedRead(deskStorage());
function deskWsCollapsedSet() { return deskWsCollapsed; }

// deskEntries: the desktop list as reconcile items, a header before each
// group's rows (none while the group is collapsed). Keys are "grp:<key>" for
// headers and the session id for rows.
function deskEntries(sessions) {
  const out = [];
  for (const g of deskGroups(sessions, deskWsCollapsed)) {
    out.push({ id: "grp:" + g.key, header: true, key: g.key, label: g.label, path: g.path, count: g.count, waiting: g.waiting, dots: g.dots, collapsed: g.collapsed });
    if (!g.collapsed) for (const s of g.sessions) out.push({ id: s.id, s });
  }
  return out;
}

// deskListPaint: the one list's reconcile, on the desktop and on the phone; it returns the id -> row map.
function deskListPaint() {
  return reconcileRows($("sessions"), deskEntries(lastSessions), (it) => renderDesktopEntry(it, mobileActive(window.innerWidth)),
    (it) => (it.header ? deskWsHeaderSig(it) : rowSig(it.s, rowLocal(it.s))));
}

// toggleWsGroup: flips a group and remembers it (one memory for the desktop and the phone). A rename, a reply or
// the store's unlock form holds the list: then only the stored state changes and the next poll applies it.
// Otherwise the list repaints and
// focus moves to the rebuilt header's toggle (the old one is gone, and Enter or
// Space on it would leave focus on <body>).
function toggleWsGroup(key) {
  wsCollapsedToggle(deskWsCollapsed, key);
  wsCollapsedWrite(deskStorage(), deskWsCollapsed);
  if (editing || replyFocused || storeUnlockFocused() || !lastSessions.length) return;
  const rows = deskListPaint();
  syncSelectedRow();
  const h = rows.get("grp:" + key);
  const tog = h && h.querySelector(".wtog");
  if (tog) tog.focus();
}

// buildCardComposer: the one-line reply composer a desktop needs-you card
// carries — the ask/turn body and the SSO body build it the same way.
function buildCardComposer(s) {
  return buildReplyComposer(s, {
    // cur is the poll's live copy (buildReplyComposer's refresh), not `s`.
    replyable: (cur) => cur.replyable,
    pending: (cur) => cur.need === "ask",
    ariaLabel: "Reply to " + (s.name || s.id),
    submitOnEnter: true,
    afterSend: () => {
      // No forced rebuild here: pendingSends IS already part of rowSig (via
      // rowLocal's `sending`), so refreshSessions()'s own reconcile already
      // rebuilds this card whenever anything it renders actually changed —
      // typically `activity` itself, moving off "waiting" once the send
      // lands. A forced rebuild used to run unconditionally here and
      // clobbered this exact card's `why` text (just set by the send's failure
      // path, or left blank on success) with whatever a
      // freshly-built composer's gate reason says — hiding the one error
      // message an operator most needs to see right after a failed send.
      refreshSessions();
    },
  });
}

// stripOpenButton: the ask strip's "Open terminal": show me the agent, so no
// drawer stays over it, then focus (or open) the session's terminal. One builder
// for the three strip bodies (store, ask card, SSO).
function stripOpenButton(s) {
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm";
  b.textContent = "Open terminal";
  b.onclick = () => { closeDrawerFor(s.id); openTerminal(s.id, s.name, { agent: true }); };
  return b;
}

// renderNeedsBody builds the expanded part of a desktop needs-you card
// (cardContent decides which blocks). Sends go through the one gated path —
// sendState here, canReply on the server — and never offer digits (see
// cardContent). It shares its composer with togglePeek's inline reply panel
// via buildReplyComposer — see that function's own comment for what differs
// between the two callers.
//
// opts.strip: the body of the desktop ask strip over a pane (tabs.js
// buildNeedStrip). Same blocks, same gates and the same sendAnswer; only the
// wording of two buttons differs ("Yes", not "1 Yes", and "Open terminal"), and
// the open button also closes a drawer, as the pane header's Terminal tab does.
//
// opts.phone (with strip): the same strip under the phone's header (#term-ask). It is the phone's one answer
// area and `Reply…` opens the reply sheet, which carries the composer and the per-session opt-in: no composer,
// no Enable / Disallow replies, no Open terminal (the phone is on the terminal). The why line is the short
// ASK_REPLIES_OFF_REASON, not the config.json instructions a phone cannot act on. A turn (not an ask) is only
// its `Reply…` (screen-budget design §2 A3): no one-line text, the sheet shows the last message.
function renderNeedsBody(s, opts) {
  const inStrip = !!(opts && opts.strip);
  const phone = inStrip && !!(opts && opts.phone);
  // The strip's one line is plain text (plainSummary); the expanded view still
  // shows the raw message.
  const c = cardContent(s, { plain: inStrip });
  // An expired AWS sign-in outranks turn/ask for which card shows.
  if (c.sso) return renderSSOBody(s, { mobile: false, strip: inStrip, phone });
  // A locked store: the card is the unlock form (store.js).
  if (c.unlock) {
    const sb = renderStoreBody(s, { mobile: false, strip: inStrip, phone });
    if (inStrip && !phone) {
      // The store card has no Open of its own; the strip always offers one.
      const sacts = document.createElement("div");
      sacts.className = "nacts";
      sacts.appendChild(stripOpenButton(s));
      sb.appendChild(sacts);
    }
    return sb;
  }
  if (c.login) return renderClaudeLoginBody(s, { phone }); // claudelogin.js
  const body = document.createElement("div");
  body.className = "nbody";
  const phoneReply = () => {
    const rb = document.createElement("button");
    rb.type = "button";
    rb.className = "btn btn-sm";
    rb.textContent = "Reply…";
    rb.onclick = (e) => { e.stopPropagation(); openReplySheet(s); };
    return rb;
  };
  const page = inStrip && !c.ask && opts.page || null; // the page the agent ended its turn with (openpage.js openPageNow), given by the strip
  // A turn on the phone is one row, the label, `Open page: …` and `Reply…` (design §2 A3); with neither the phone builds no strip
  // for it at all (tabs.js phoneStripWanted). A turn has no Yes/No and no why line.
  if (phone && !c.ask) {
    const acts = document.createElement("div");
    acts.className = "nacts";
    if (page) acts.appendChild(openPageButton(s, page));
    if (globalThis.repliesEnabled === true && s.claude) acts.appendChild(phoneReply());
    if (acts.children.length) body.appendChild(acts);
    return body;
  }
  // The text block doubles as the expand/collapse control — the sidebar's old
  // togglePeek "Show the full message" peek, restored here for the card. A
  // real interactive element (role+tabindex+aria-expanded), not a click
  // handler on a plain div, so it is reachable and announced the same way the
  // row's own summary line (renderSession) already is.
  const expanded = cardExpanded.has(s.id);
  const txt = document.createElement("div");
  txt.className = c.ask ? "peektxt ask" : "peektxt";
  txt.setAttribute("role", "button");
  txt.setAttribute("tabindex", "0");
  txt.setAttribute("aria-expanded", expanded ? "true" : "false");
  const toggleLabel = expanded ? "Hide the full message" : "Show the full message";
  txt.title = toggleLabel;
  txt.setAttribute("aria-label", toggleLabel);
  // An ask in the strip keeps the command on line 1 whether or not it is
  // expanded (F51): expanding wraps it and adds below it, it never swaps the line
  // just read for the agent's message. Any other card shows the full message in
  // place of its one-line summary.
  const askStrip = inStrip && c.ask;
  const bash = askStrip ? bashCommand(s.ask) : null;
  const cached = expanded ? cardPeekCache.get(s.id) : undefined;
  if (expanded && !askStrip) {
    txt.textContent = cached ? cached.text : "Loading…";
    txt.classList.toggle("muted", !!(cached && cached.muted));
  } else if (bash !== null) {
    // "Asks to run" is the label's, so a Bash call is its command alone (frame m1-1); every other tool
    // keeps Tool(args). The expanded strip keeps this line too (F51), and the full command is below it.
    txt.textContent = bash;
  } else {
    txt.textContent = c.text;
  }
  const toggle = (e) => { e.stopPropagation(); toggleCardPeek(s); };
  txt.onclick = toggle;
  txt.onkeydown = (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(e); } };
  body.appendChild(txt);
  syncMaskHint(txt, txt.textContent);
  // The message the agent said before the call, on its own line under the
  // command. A pending tool call often has none ("No message yet.", muted): then
  // there is no line, and nothing shows while it loads.
  if (askStrip && cached && !cached.muted && cached.text) {
    const msg = document.createElement("div");
    msg.className = "askmsg";
    msg.textContent = cached.text;
    body.appendChild(msg);
    syncMaskHint(msg, cached.text);
  }

  // The full command, once expanded — what Yes/No will answer. textContent
  // only; wrapped, monospace (spec §2.5).
  const ans = answerState(s, expanded, cardAskSeen.get(s.id));
  if (expanded && c.ask && s.ask_full) {
    const pre = document.createElement("pre");
    pre.className = "askfull";
    pre.textContent = s.ask_full;
    body.appendChild(pre);
  }

  let composer = null;
  if (c.reply && !phone) {
    composer = buildCardComposer(s);
    body.appendChild(composer.form);
    composer.refresh();
  }

  const acts = document.createElement("div");
  acts.className = "nacts";
  // The strip's action row (.nacts) is all the kit's 24px .btn-sm (Yes also the amber .btn-yes), like Open
  // terminal. The reply composer's send (buildReplyComposer) keeps its own height.
  const sm = inStrip ? " btn-sm" : "";
  if (c.enableReplies && !phone) {
    const en = buildEnableRepliesButton(s.id, () => {
      // replyable is in the signature, so the card re-rendered with its reply
      // field; land the operator in it rather than on <body>.
      // Desktop has no card: the field is in the ask strip over the pane.
      const li = sessionRowFor(s.id);
      const strip = mobileActive(window.innerWidth) ? null : Array.from(document.querySelectorAll(".needstrip")).find((n) => n.dataset.sid === s.id);
      const fld = (li && li.querySelector(".nbody .fld")) || (strip && strip.querySelector(".fld"));
      if (fld) fld.focus();
    });
    if (inStrip) en.classList.add("btn-sm");
    acts.appendChild(en);
  }
  if (c.reply && !phone) {
    // The card's counterpart to the sidebar peek panel's "Allow replies from
    // here" checkbox — restoring the one function that checkbox served (reply
    // permission must stay revocable from the sidebar) now that the card is
    // the surface an operator actually answers from.
    const dis = document.createElement("button");
    dis.type = "button";
    dis.className = "btn" + sm;
    dis.textContent = "Disallow replies";
    dis.title = "Revoke this session's sidebar-reply permission";
    dis.onclick = async () => {
      dis.disabled = true;
      if (!(await postReplyable(s.id, false))) {
        dis.disabled = false;
        showToast("Could not change the reply setting", { error: true });
        return;
      }
      await refreshSessions();
    };
    acts.appendChild(dis);
  }
  if (ans.show) {
    // Both buttons, built first and kept in `pair` — a click on either must
    // disable BOTH synchronously (before the await inside sendAnswer), or the
    // sibling stays clickable for the whole round trip and silently no-ops
    // through the pendingAnswers latch instead of visibly going inert.
    const pair = [["yes", inStrip ? "Yes" : "1 Yes"], ["no", "No"]].map(([choice, label]) => {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "btn" + sm + (inStrip && choice === "yes" ? " btn-yes" : "");
      b.textContent = label;
      b.disabled = !ans.enabled || pendingAnswers.has(s.id);
      b.classList.toggle("off", b.disabled);
      if (ans.title) b.title = ans.title;
      b.dataset.choice = choice;
      return b;
    });
    for (const b of pair) {
      b.onclick = (e) => {
        e.stopPropagation();
        for (const sib of pair) { sib.disabled = true; sib.classList.add("off"); }
        sendAnswer(s, b.dataset.choice);
      };
      acts.appendChild(b);
    }
  }
  if (phone) {
    if (globalThis.repliesEnabled === true && s.claude) acts.appendChild(phoneReply());
  } else if (inStrip) {
    if (page) acts.appendChild(openPageButton(s, page));
    acts.appendChild(stripOpenButton(s));
  }
  else {
    const open = document.createElement("button");
    open.type = "button";
    open.className = c.ask ? "btn pri" : "btn";
    open.textContent = c.ask ? "Open to answer" : "Open";
    open.onclick = () => openTerminal(s.id, s.name, { agent: true });
    acts.appendChild(open);
  }
  if (!phone || acts.children.length) body.appendChild(acts);
  // The one line that says why an ask has no live Yes/No (answerState): replies
  // off (F50), not expanded yet (F51), or a prompt too long to show here.
  const askWhy = inStrip && !phone ? askStripReason(s, ans.note || ans.reason) : (ans.note || ans.reason);
  if (askWhy) {
    const why = document.createElement("span");
    why.className = "peek-why";
    why.textContent = askWhy;
    body.appendChild(why);
  }
  if (composer) body.appendChild(composer.why);
  return body;
}

// --- AWS sign-in expired (M3b): the SSO needs-you card ------------------------
//
// A boxed session whose AWS sign-in lapsed shows this card instead of the
// ask/turn one (cardContent decides). "Sign in" starts a device-code flow on the
// host (the daemon runs `aws sso login`); the code and page URL come back to
// this browser session only. While a flow is open ONE 3 s poll per session reads
// GET .../aws until it ends; the poller is dropped the moment the session leaves
// the list or stops needing a sign-in (pruneSSO, from refreshSessions), so no
// timer outlives its card.
const ssoFlows = new Map();        // id -> login state {state, uri, uri_trusted, code, expires} | {fallback: command}
const ssoStatus = new Map();       // id -> last GET .../aws body (carries the host command)
const ssoStatusAsked = new Set();  // ids whose status was requested (one fetch per card lifetime)
const ssoStatusFailed = new Map(); // id -> failed status fetches, so a failure moves the card's rowSig and a later render retries
const ssoPollers = new Map();      // id -> interval handle, only while a flow is open
const ssoPolling = new Set();      // ids with a poll request in flight
const ssoStarting = new Set();     // ids whose sign-in POST is in flight
const SSO_POLL_MS = 3000;

function ssoPath(id, tail) { return "/api/sessions/" + encodeURIComponent(id) + "/aws" + (tail || ""); }
// ssoTarget: the connection the Sign in button will name for session id, so the
// command, the flow and the POST all talk about the same source ("" legacy).
function ssoTarget(id) {
  return ssoSignInName(lastSessions.find((x) => x.id === id));
}
function ssoCommand(id) {
  const st = ssoStatus.get(id);
  return ssoCommandOf(st && st.sso, ssoTarget(id));
}

// ssoLocalSig: what the SSO card reads beyond the session record, for rowSig, so
// a flow moving on (code arrived, signed in, failed) rebuilds the card and
// nothing else does.
function ssoLocalSig(id) {
  const f = ssoFlows.get(id) || {};
  return [f.state || "", f.code || "", f.uri || "", f.uri_trusted ? 1 : 0, f.expires || "", f.fallback || "",
    ssoStatus.has(id) ? 1 : 0, ssoStatusFailed.get(id) || 0, ssoCommand(id), ssoStarting.has(id) ? 1 : 0].join("~");
}

const SSO_DONE_TOAST = "Signed in. The agent's next AWS call works. Tell it to retry if it stopped.";

// ssoDone: id -> the session's activity at the last look, for each session whose
// AWS sign-in THIS tab finished (F63). The pane keeps SSO_DONE_TOAST as a line
// with a ✕ (tabs.js buildSSODoneLine) after the toast is gone, because the retry
// hint is the part an operator needs a minute later. The broker clears the need
// at sign-in, so the sign-in card is gone before the line matters: this is its own
// state, not the card's. pruneSSODone decides each poll whether it stays.
const ssoDone = new Map();

// ssoDoneHeard: the ids whose kept line has been drawn as a live region already. The strip
// is rebuilt whenever something else on it moves, and a rebuilt live region reads out again:
// the line is announced the first time it appears for a sign-in, and drawn silently after.
// It follows ssoDone: a line that goes away (or a new sign-in) is announced fresh next time.
const ssoDoneHeard = new Set();

// ssoDoneFirstShow: true the first time the line for `id` is drawn since its sign-in
// finished (buildSSODoneLine adds role="status" then and only then).
function ssoDoneFirstShow(id) {
  if (ssoDoneHeard.has(id)) return false;
  ssoDoneHeard.add(id);
  return true;
}

// markSSODone: this tab's sign-in for `id` just finished (next to the toast).
function markSSODone(id) {
  const s = lastSessions.find((x) => x.id === id);
  ssoDone.set(id, s ? s.activity : "");
  ssoDoneHeard.delete(id);
  // The strip is drawn from the poll; do not wait for the next one.
  if (!mobileActive(window.innerWidth)) cells.forEach((c) => c.repaintReply());
}

// ssoDoneShown: whether the pane draws the line for session `s`: kept, and not
// while the record still shows an expired sign-in (that strip is the form).
function ssoDoneShown(s) {
  return !!s && ssoDone.has(s.id) && s.need !== "sso" && connSSOSources(s).length === 0;
}

// pruneSSODone: one look per poll. A line stays while the session has not gone
// from not working to working (ssoDoneKeep); a session that left the list or
// ended drops it. Runs in refreshSessions right after pruneSSO.
function pruneSSODone() {
  const byId = new Map(lastSessions.map((s) => [s.id, s]));
  for (const [id, prev] of Array.from(ssoDone)) {
    const s = byId.get(id);
    if (s && ssoDoneKeep(prev, s.activity, !!s.exited)) ssoDone.set(id, s.activity);
    else { ssoDone.delete(id); ssoDoneHeard.delete(id); }
  }
}

// ssoDoneToast: the toast and the kept line for a sign-in this tab just finished. The toast carries
// "Tell it to retry" only where the session already takes replies (ssoRetryOffer on the live record).
function ssoDoneToast(id) {
  const s = lastSessions.find((x) => x.id === id);
  const offer = ssoRetryOffer(s);
  showToast(SSO_DONE_TOAST, offer ? { link: { label: "Tell it to retry", run: () => ssoRetry(id) } } : {});
  markSSODone(id);
}

// ssoRetriesSending: the ids with a retry in flight, so a second press while it goes sends nothing.
const ssoRetriesSending = new Set();

// ssoRetry: "Tell it to retry". Reads the live session again (replies can be switched off between the sign-in
// and the press) and sends the fixed SSO_RETRY_TEXT through sendReplyFor, the one reply path, which maps
// 403/409/410/400 and which Manager.SendMessage gates server-side. Sends nothing when the offer is gone.
async function ssoRetry(id) {
  const s = lastSessions.find((x) => x.id === id);
  if (!ssoRetryOffer(s)) {
    // Say which: replies off for everyone, the session left the list, it ended, or it never opted in to replies.
    showToast(globalThis.repliesEnabled !== true ? "Replies are not enabled for this session."
      : !s ? "That session is gone."
        : s.exited ? "That session has stopped."
          : "This session does not take replies.", { error: true });
    return;
  }
  if (ssoRetriesSending.has(id)) return;
  ssoRetriesSending.add(id);
  try {
    if (await sendReplyFor(s, SSO_RETRY_TEXT)) dismissSSODone(id);
  } finally {
    ssoRetriesSending.delete(id);
  }
}

// dismissSSODone: the ✕.
function dismissSSODone(id) {
  ssoDone.delete(id);
  ssoDoneHeard.delete(id);
  cells.forEach((c) => c.repaintReply());
}

// pruneReplyFlash: the line a send left under a reply field (replyFlash) goes with
// its session. Both lines time themselves out, but only when a field reads them,
// so a session that left the list must not keep one.
function pruneReplyFlash() {
  const ids = new Set(lastSessions.map((s) => s.id));
  for (const id of Array.from(replyFlash.keys())) if (!ids.has(id)) replyFlash.delete(id);
}

// keysHeld: a session is asked for now, and opens when the server answers, seconds later. Call what this returns just before it opens: the
// place the person has gone on typing in since, or null: then the new session gets the keyboard. `own`: what the new one takes the place of.
let keysSeq = 0; // presses and keys, anywhere in the page
for (const type of ["keydown", "pointerdown"]) document.addEventListener(type, () => { keysSeq++; }, true);
function keysHeld() {
  const seq = keysSeq;
  return (own) => {
    const at = document.activeElement;
    return keysSeq !== seq && escOwnedBy(at) && !(own && own.contains(at)) ? at : null;
  };
}

// keysBack: and call this with it when the session is open. The keyboard goes back there; when that place is covered or gone nobody has it.
// What is being typed never lands in the session that has just appeared: in a shell it would run. A question that is open keeps it until
// it is answered: its close gives the keyboard to that session (shell.js focusTerminal).
function keysBack(at) {
  if (!at) return;
  const t = focusedTerminal();
  if (t) t.keysAway = true; // nor does its socket take it when it opens (terminal-tab.js takesKeys)
  if (document.activeElement === at) return;
  const asks = [...document.querySelectorAll("dialog[open]")].pop();
  if (asks) { asks.addEventListener("close", () => { if (at.isConnected && at.getClientRects().length) keysBack(at); }, { once: true }); return; }
  if (!at.isConnected || !at.getClientRects().length) { document.activeElement.blur(); return; }
  const cell = cells.find((c) => c.el.contains(at));
  if (cell) { setFocusedCell(cell); cell._noteDockFocus(at); }
  at.focus({ preventScroll: true });
}

// pruneKept: what a session was left with (its half-typed reply, what its files, its tree and its Changes list showed) goes when the
// list no longer names it. A stopped session and an ended one are still named, and keep theirs. An empty list drops nothing: it is what
// a page has before its first poll.
function pruneKept() {
  if (!lastSessions.length) return;
  const live = new Set(lastSessions.map((s) => s.id));
  for (const id of [...replyDrafts.keys()]) if (!live.has(id)) replyDrafts.delete(id);
  dockLeftPrune(live);
  ftLeftPrune(live);
  dkcTopsPrune(live);
}

// ssoAdopt: take a GET .../aws body: cache it and follow the flow it carries.
function ssoAdopt(id, body) {
  ssoStatus.set(id, body || {});
  const login = ssoLoginOf(body && body.sso, ssoTarget(id));
  const cur = ssoFlows.get(id);
  if (login) {
    ssoFlows.set(id, login);
    if (login.state === "waiting") startSSOPoll(id);
  } else if (cur && !cur.fallback) {
    ssoFlows.delete(id); // the server no longer holds this flow
  }
}

// ensureSSOStatus: fetch the host command (and any flow already running, e.g.
// after a reload) when the card renders. A failed fetch (network, non-200, bad
// JSON) stores nothing and clears "asked", so the next render of the card asks
// again; ssoStatusFailed is in the card's rowSig, so that render comes with the
// next list poll: one retry per poll, never a tight loop.
function ensureSSOStatus(id) {
  if (ssoStatus.has(id) || ssoStatusAsked.has(id)) return;
  ssoStatusAsked.add(id);
  fetch(ssoPath(id)).then((res) => (res.status === 200 ? res.json() : null), () => null).catch(() => null).then((body) => {
    const s = lastSessions.find((x) => x.id === id);
    if (!s || s.need !== "sso") return; // the card went away while this was in flight
    if (!body || typeof body !== "object") {
      ssoStatusAsked.delete(id);
      ssoStatusFailed.set(id, (ssoStatusFailed.get(id) || 0) + 1);
      return; // the next poll's rowSig sees the counter move and re-renders
    }
    ssoStatusFailed.delete(id);
    ssoAdopt(id, body);
    refreshSessions();
  });
}

function startSSOPoll(id) {
  if (ssoPollers.has(id)) return;
  ssoPollers.set(id, setInterval(() => ssoPollTick(id, false), SSO_POLL_MS));
}
function stopSSOPoll(id) {
  const h = ssoPollers.get(id);
  if (h !== undefined) clearInterval(h);
  ssoPollers.delete(id);
}

// ssoPollTick: one read of the flow. `last` is pruneSSO's final look after the
// need cleared: a finished sign-in clears the need before the poller sees "ok",
// so this is the only place the success toast (and the pane's kept line,
// markSSODone) can still come from. It never writes the card's maps (the card is gone).
async function ssoPollTick(id, last) {
  if (ssoPolling.has(id)) return;
  ssoPolling.add(id);
  let status = 0;
  let body = null;
  try {
    const res = await fetch(ssoPath(id));
    status = res.status;
    if (status === 200) body = await res.json();
  } catch (_) { /* transient: keep polling */ }
  ssoPolling.delete(id);
  if (status === 404 || status === 410) { stopSSOPoll(id); return; }
  if (!body) return;
  const login = ssoLoginOf(body.sso, ssoTarget(id));
  const state = login ? login.state : "";
  if (last) {
    if (state === "ok") { ssoDoneToast(id); }
    return;
  }
  if (!ssoPollers.has(id)) return; // stopped while the request was in flight
  const before = ssoLocalSig(id);
  ssoAdopt(id, body);
  if (state !== "waiting") {
    stopSSOPoll(id);
    if (state === "ok") { ssoDoneToast(id); }
  }
  if (ssoLocalSig(id) !== before || state !== "waiting") refreshSessions();
}

// pruneSSO: drop SSO state (and any poller) for a session that left the list or
// no longer needs a sign-in.
function pruneSSO() {
  const byId = new Map(lastSessions.map((s) => [s.id, s]));
  const ids = new Set([...ssoFlows.keys(), ...ssoStatus.keys(), ...ssoStatusAsked, ...ssoStatusFailed.keys(), ...ssoPollers.keys()]);
  for (const id of ids) {
    const s = byId.get(id);
    if (s && s.need === "sso") continue;
    if (ssoPollers.has(id)) {
      stopSSOPoll(id);
      if (s) ssoPollTick(id, true);
    }
    ssoFlows.delete(id);
    ssoStatus.delete(id);
    ssoStatusAsked.delete(id);
    ssoStatusFailed.delete(id);
  }
}

// ssoSignIn: start the device-code flow. 502 means the daemon could not run the
// sign-in here; the body carries the command the human can run on the host.
async function ssoSignIn(s) {
  const id = s.id;
  if (ssoStarting.has(id)) return;
  ssoStarting.add(id);
  let status = 0;
  let body = null;
  try {
    // A session with named connections says which one to sign in (the server
    // resolves its recorded source profile); the legacy request has no body.
    const name = ssoSignInName(s);
    const res = await fetch(ssoPath(id, "/sso-login"), name
      ? { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ name: name }) }
      : { method: "POST" });
    status = res.status;
    try { body = await res.json(); } catch (_) { body = null; }
  } catch (_) { status = 0; }
  ssoStarting.delete(id);
  if (status === 200 && body && body.login) {
    ssoFlows.set(id, body.login);
    if (body.login.state === "waiting") startSSOPoll(id);
    else if (body.login.state === "ok") { ssoDoneToast(id); }
  } else if (status === 502) {
    ssoFlows.set(id, { fallback: (body && body.command) || ssoCommand(id) });
  } else {
    showToast(status === 0 ? "Sign-in failed: no connection."
      : status === 403 ? "Only a signed-in browser session can start an AWS sign-in."
        : status === 404 || status === 410 ? "That session is gone."
          : "Sign-in failed (" + status + ").", { error: true });
  }
  refreshSessions();
}

// ssoModel: ssoCard's model, fed from the page's own flow/status caches.
function ssoModel(s) {
  const flow = ssoFlows.get(s.id);
  const m = ssoCard(s, { sso: { command: ssoCommand(s.id), login: flow && !flow.fallback ? flow : null } });
  m.fallback = flow && flow.fallback ? flow.fallback : "";
  if (!m.command) m.command = m.fallback;
  return m;
}

function ssoNote(text) {
  const p = document.createElement("p");
  p.className = "ssonote";
  p.textContent = text;
  return p;
}

// renderSSOBody builds the SSO card's body for the desktop card and the mobile
// card (`mobile`: no composer or Open of its own, the mobile card has its own
// Reply…/Open row; `bare`: the Access view's card, which has neither either).
// Every server-provided string (the card text, the code, the URL, the command)
// goes in through textContent; the URL becomes a link only when ssoCard says it
// is trusted, and its href is set as a property.
function renderSSOBody(s, opts) {
  const mobile = !!(opts && opts.mobile);
  const inStrip = !!(opts && opts.strip); // the desktop ask strip (tabs.js buildNeedStrip)
  const bare = !!(opts && opts.bare); // the Access view's card (accesstab.js): no Open, no reply box
  ensureSSOStatus(s.id);
  const m = ssoModel(s);
  const body = document.createElement("div");
  body.className = mobile ? "ssocard mssocard" : "nbody ssocard";

  const txt = document.createElement("div");
  txt.className = "ssotxt";
  txt.textContent = m.text;
  body.appendChild(txt);

  const l = m.login;
  if (l && l.state === "waiting") {
    if (l.code) {
      const code = document.createElement("div");
      code.className = "ssocode";
      code.setAttribute("aria-label", "Sign-in code");
      code.textContent = l.code;
      body.appendChild(code);
    }
    const note = ssoNote("");
    if (l.link) {
      const a = document.createElement("a");
      a.className = "ssolink";
      a.textContent = "Open sign-in page";
      a.href = l.link;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      note.appendChild(a);
    } else if (l.plain) {
      note.appendChild(document.createTextNode("Sign-in page: " + l.plain));
    }
    if (l.expires) {
      const t = hhmm(l.expires);
      if (t) note.appendChild(document.createTextNode((note.childNodes.length ? " · " : "") + "expires " + t));
    }
    if (note.childNodes.length) body.appendChild(note);
    if (!l.link && l.plain) {
      // Off AWS's sign-in hosts: never a link, but one click copies the long address (credentials.js ssoFlowNodes says the same).
      // .ssowarn wraps: beside the text on a desktop, under it on a phone (where the button is 44 px tall).
      const warn = ssoNote("");
      warn.classList.add("ssowarn");
      const wt = document.createElement("span");
      wt.textContent = "That address is not on AWS's usual sign-in domains. Check it before you sign in.";
      warn.appendChild(wt);
      const cp = document.createElement("button");
      cp.type = "button";
      cp.className = "btn btn-sm";
      cp.textContent = "Copy address";
      cp.onclick = () => copyText(l.plain, (ok) => {
        showToast(ok ? "Address copied" : "Could not copy. Select the address and copy it.", { error: !ok });
      });
      warn.appendChild(cp);
      body.appendChild(warn);
    }
  } else if (l && l.state === "failed") {
    body.appendChild(ssoNote("Sign-in did not finish. Try again, or run the host command."));
  } else if (m.fallback) {
    body.appendChild(ssoNote("Sign-in from here is not available right now; run this on the host:"));
  }

  const waiting = !!(l && l.state === "waiting");
  const acts = document.createElement("div");
  acts.className = "nacts";
  const signIn = document.createElement("button");
  signIn.type = "button";
  // In the strip's action row (.nacts) every button is the kit's 24px .btn-sm, Open terminal's size (renderNeedsBody
  // does the same). The reply composer's send and the locked-store form's Unlock keep their own height.
  const sm = inStrip ? " btn-sm" : "";
  signIn.className = "btn pri" + sm;
  signIn.textContent = waiting ? "Waiting for sign-in…" : l && l.state === "failed" ? "Try again" : "Sign in";
  signIn.disabled = waiting || ssoStarting.has(s.id);
  signIn.classList.toggle("off", signIn.disabled);
  signIn.onclick = () => ssoSignIn(s);
  acts.appendChild(signIn);

  const copy = document.createElement("button");
  copy.type = "button";
  copy.className = "btn" + sm;
  copy.textContent = "Copy host command";
  copy.disabled = !m.command;
  copy.classList.toggle("off", copy.disabled);
  copy.onclick = () => copyText(m.command, (ok) => {
    showToast(ok ? "Command copied" : "Could not copy. Select the command and copy it.", { error: !ok });
  });
  acts.appendChild(copy);

  if (!mobile && !bare && !(opts && opts.phone)) {
    if (inStrip) acts.appendChild(stripOpenButton(s));
    else {
      const open = document.createElement("button");
      open.type = "button";
      open.className = "btn";
      open.textContent = "Open";
      open.onclick = () => openTerminal(s.id, s.name);
      acts.appendChild(open);
    }
  }
  body.appendChild(acts);

  // Always shown as text as well: the clipboard can be unavailable here (plain
  // HTTP, an iframe), and the command is what the human types on the host.
  if (m.command) {
    const cmd = document.createElement("pre");
    cmd.className = "ssocmd";
    cmd.textContent = m.command;
    body.appendChild(cmd);
  }

  // P8: an SSO card does not take the reply box away from a replyable session.
  if (!mobile && !bare && !(opts && opts.phone) && m.reply) { // the phone's reply strip is the one composer
    const composer = buildCardComposer(s);
    body.appendChild(composer.form);
    composer.refresh();
    body.appendChild(composer.why);
  }
  return body;
}

// editing guards the inline rename: while true, the background poll must NOT
// re-render the list (that would destroy the input + focus) and a stray click
// must not open a pane.
let editing = false;

// renameActive: is an inline rename open? A terminal asks before it takes the
// keyboard (TerminalTab.grabFocus): a double-click on a name opens the pane on
// its first click, and the pane focuses itself later (onShow, or its socket
// opening), after the second click opened the input. Taking focus then would
// blur-commit the rename and send what the operator types to the session's PTY.
function renameActive() { return editing; }

// startRename swaps the name span for an input; Enter/blur commit, Esc cancels.
// A single finish(commit) guarded by `finished` prevents Enter+blur double-commit
// and Esc+blur commit-on-cancel.
function startRename(li, span, s) {
  if (editing) return;
  // A detached row must not proceed: setting `editing` below freezes the
  // poll's list rebuild (see the comment on `editing`), and an input swapped
  // into a subtree nobody can see can never fire the blur/Enter/Escape that
  // would clear the flag again. Silent bail, not an error — the row can
  // legitimately be gone by the time a caller reaches this.
  if (!li.isConnected) return;
  editing = true;
  const cur = s.name || s.id;
  const input = document.createElement("input");
  input.type = "text";
  input.className = "ren-input";
  input.value = cur;
  // span's parent is .sname now, not li directly (the row grew a .grow/.sname
  // wrapper) — swap it out of its real parent, not the row.
  const parent = span.parentNode;
  let finished = false;
  const finish = async (commit) => {
    if (finished) return;
    finished = true;
    editing = false;
    const v = input.value.trim();
    const save = commit && v && v !== cur;
    // Put the name back first, whatever happens next: the list's keyed reconcile
    // keeps a row whose signature has not changed, so refreshSessions() alone
    // never rebuilds it, and after Escape, an unchanged name or a failed save the
    // row kept the dead input and no name. Removing the focused input fires its
    // blur, which `finished` turns away. A save shows the new name at once and
    // takes it back if the save fails; a nested shell keeps its "shell N" label.
    const was = span.textContent;
    const nested = li.classList.contains("nested");
    // An unread row's accessible name carries the name too (rowseen.js), so it follows.
    const name = (text) => {
      span.textContent = text;
      if (span.getAttribute && span.getAttribute("aria-label")) span.setAttribute("aria-label", text + SEEN_ARIA);
    };
    if (save && !nested) name(v);
    if (input.parentNode) input.parentNode.replaceChild(span, input);
    if (save) {
      try {
        const info = await api("/api/sessions/" + encodeURIComponent(s.id), {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ name: v }),
        });
        // The server caps a name at 64 runes: show the one it stored. A cap that
        // lands on the old name leaves the row's signature unchanged, so no
        // refresh would correct the label.
        const stored = (info && info.name) || v;
        if (!nested) name(stored);
        retitleTerminal(s.id, stored);
      } catch (e) {
        name(was);
        const f = toastFailText("rename " + cur, e);
        showToast("Rename failed: " + e.message, { error: true, human: f.text, detail: f.detail });
      }
    }
    refreshSessions();
  };
  input.onkeydown = (e) => {
    if (e.key === "Enter") { e.preventDefault(); finish(true); }
    else if (e.key === "Escape") { e.preventDefault(); finish(false); }
  };
  input.onblur = () => finish(true);
  parent.replaceChild(input, span);
  input.focus();
  input.select();
}

// seenSync: what is on screen now counts as looked at (rowseen.js), and the rows' marks and ages are painted in
// place. full: a list that just arrived; otherwise (a focus, a pane) nothing is marked or dropped, as this page's
// list may be old. Desktop only, and never before the first list: an empty one would drop every stored mark.
function seenSync(full) {
  if (!sessionsLoaded || typeof seenRun !== "function" || mobileActive(window.innerWidth)) return;
  seenRun(full ? lastSessions : null, lookedAtIds());
  paintRowsSeen($("sessions"), lastSessions, Date.now());
}
// seenLooked waits for the code that is running to end: a layout put back after a reload, or a tab moved between panes,
// brings each tab to the front for a moment, and nobody has looked at those.
let seenQueued = false;
function seenLooked() {
  if (seenQueued) return;
  seenQueued = true;
  Promise.resolve().then(() => { seenQueued = false; seenSync(false); });
}

// lastSessions caches the most recent poll so the command palette can list
// sessions without issuing its own request on every keystroke.
let lastSessions = [];

// The collapsed Sessions bar's pip: how many of the cached sessions are
// waiting for input right now. Derived from lastSessions rather than a
// separate count so it can never drift from what the list itself would show.
function waitingCount() {
  return lastSessions.reduce((n, s) => n + (needsYou(s) ? 1 : 0), 0);
}

// selectedSessionId: which row is "selected". Selected means the focused pane
// is showing THIS session's terminal — not "has a tab open somewhere", which is
// a different question and is answered by the tab strip.
//
// null is a real answer, not a missing one: when the focused pane shows a file
// viewer or holds no tabs at all, no agent is receiving your keystrokes, and
// lighting up whichever row was last selected would say otherwise.
function selectedSessionId() {
  const t = typeof focusedTerminal === "function" ? focusedTerminal() : null;
  return t ? t.id : null;
}

// syncSelectedRow repaints just the selection, without rebuilding the list. The
// focus ring moves on mousedown; the list rebuilds every three seconds. Waiting
// for the poll would leave the highlight visibly behind the click.
function syncSelectedRow() {
  const id = selectedSessionId();
  const ul = $("sessions");
  if (!ul) return;
  // inpane: sessions with a tab open in ANY pane, not only the focused one.
  const open = new Set();
  eachTerminal((t) => open.add(t.id));
  for (const li of ul.children) {
    if (!li.classList || !li.classList.contains("srow")) continue;
    li.classList.toggle("sel", !!id && li.dataset.sid === id);
    li.classList.toggle("inpane", open.has(li.dataset.sid));
  }
  renderRail48(); // the focus ring moved, so .ri.on must move with it
}

// rowLocal: the page-local inputs a desktop row renders, for rowSig. Must list
// exactly what renderSession reads beyond the session record itself.
function rowLocal(s) {
  const tab = terminalTabFor(s.id);
  return {
    // The phone's row differs from the desktop's (account chip, action sheet, guard warning only): crossing the
    // breakpoint rebuilds every row in the other flavour.
    phone: mobileActive(window.innerWidth),
    killing: killing.has(s.id),
    heldHere: !!tab && tab.status() === "connected",
    // Parked on "taken over": the row reads "open in another tab" (F55). Not
    // derivable from the session record, so it must move the signature.
    takenOver: !!tab && tab.status() === "taken over",
    // No context %: the compact row does not draw it (the pane header does), and
    // it moves every few minutes, which would rebuild the row for nothing.
    boxRuntime: boxRuntime,
    // The kind icon reads the session's profile, and the profile list lands after the first render.
    kind: deskRowKind(s, profiles.find((p) => p.name === s.agent)),
    // The reply surfaces are built only when /api/meta says replies are on, and
    // that answer lands after the first render, so it must move the signature.
    replies: globalThis.repliesEnabled === true,
    sending: pendingSends.has(s.id),
    expanded: cardExpanded.has(s.id),
    answering: pendingAnswers.has(s.id),
    sso: ssoLocalSig(s.id),
    // The compact row's chip turns "write" when a window opens and back when it
    // lapses, which no session field says by itself.
    elev: sessionElevated(s, Date.now()),
    // Finished since this browser looked (rowseen.js), which another tab changes too.
    unread: !mobileActive(window.innerWidth) && typeof seenUnread === "function" && seenUnread(s),
    // A nested shell's "shell N" depends on its siblings, not on its own record.
    shellLabel: isNestedShell(s, lastSessions) ? shellLabel(s, lastSessions) : "",
    // The CPU and memory line and its warnings (#130): from their own 30 s poll, not the session record.
    res: typeof resRowSig === "function" ? resRowSig(s.id, s) : "",
  };
}

// sys: the client's view of the sessions poll and of the build this tab runs, read by the title and
// favicon (titleState) and by the sidebar banner (sysBannerModel, drawn by sysbanner.js).
//   lastOkAt  ms of the last OK /api/sessions poll (null before the first)
//   failSince ms of the first failure of the current run (null while polls succeed)
//   signedOut true once any api() call answered 401; the next OK session poll clears it
//   hiddenSince ms when the tab went hidden (null while visible)
//   paused    true when the tab became visible after SYS_PAUSE_MS hidden, until the next OK poll
//   bootVersion the first meta.version this tab saw; version the latest; dismissedVersion the one the
//             user closed the "updated" banner on (it comes back for a different version)
// A 401 is signed out at once; a network failure counts as offline only after SYS_OFFLINE_MS without an
// OK poll (nmOffline), so one blip never flickers the title or the banner.
const sys = { lastOkAt: null, failSince: null, signedOut: false, hiddenSince: null, paused: false,
  bootVersion: null, version: null, dismissedVersion: "" };
function sysPollOk() {
  const wasSignedOut = sys.signedOut;
  sys.lastOkAt = Date.now(); sys.failSince = null; sys.signedOut = false; sys.paused = false;
  // Panes parked by the signed-out state reconnect now: the flag is the one thing that stopped them.
  if (wasSignedOut && typeof eachTerminal === "function") eachTerminal((t) => { if (t.resumeAfterSignIn) t.resumeAfterSignIn(); });
}
function sysPollFailed(e) {
  const now = Date.now();
  if (sys.failSince == null) sys.failSince = now;
  if (e && e.status === 401) sys.signedOut = true;
}
// A 401 on any call. api() can run before this file reaches `sys` (a const), so a not-yet-built record is a no-op.
function sysNoteSignedOut() {
  try {
    if (sys.signedOut) return;
    sys.signedOut = true;
    if (typeof sysBannerSync === "function") sysBannerSync();
    signalAttention();
  } catch (_) { /* before the record exists */ }
}
// sysSeeVersion: meta.version from initEnv and from the 30 s tick. The first one seen is the build this tab
// runs; a different one later is an update (the banner), never an automatic reload.
function sysSeeVersion(v) {
  if (!v || typeof v !== "string") return;
  if (sys.bootVersion == null) sys.bootVersion = v;
  sys.version = v;
  if (typeof sysBannerSync === "function") sysBannerSync();
}
// A tab hidden SYS_PAUSE_MS or longer shows "Paused while this tab was hidden" on return until a poll lands
// (the browser throttles background timers, so what the list shows is old). The poll is started at once.
document.addEventListener("visibilitychange", () => {
  const step = sysVisibilityStep(sys, document.hidden, Date.now()); // the 30 s rule is notifymodel.js's (R20)
  sys.hiddenSince = step.hiddenSince;
  sys.paused = step.paused;
  if (!document.hidden && typeof seenLooked === "function") seenLooked(); // the focus event can come before the tab is visible
  if (!step.poll) return;
  if (typeof sysBannerSync === "function") sysBannerSync();
  refreshSessions();
});
// Coming back to the window clears the mark of what is on screen at once, not at the next poll.
window.addEventListener("focus", () => seenLooked());
// The low-disk banner (#256) under the system banner: its own 60 s poll of /api/health/disk (diskbanner.js).
if (typeof diskBannerStart === "function") diskBannerStart();
// The Came home count (camehomepage.js): /api/came-home at load, when a return ends, and every 5 minutes.
if (typeof chStart === "function") chStart();
// The sidebar's Past sessions row (pastpage.js). The page itself asks the server for nothing until it is opened.
if (typeof psStart === "function") psStart();
// The config banner (#389): config.json edited since this serve started, so a restart applies it (configbanner.js, 60 s poll of /api/config-state).
if (typeof configBannerStart === "function") configBannerStart();
// The upgrade banner: a newer release exists; Upgrade… installs it and the page reconnects (upgradebanner.js, /api/upgrade at load and every 30 min).
if (typeof upgradeBannerStart === "function") upgradeBannerStart();
// The box-image banner (#389): a newer box image exists; Set up box runs `culibox box setup` with its progress (imagebanner.js, /api/box-image at load and every 30 min).
if (typeof imageBannerStart === "function") imageBannerStart();
// The stopped-sessions banner (reboot session restore): Reopen all / End all, repainted from each sessions poll (stoppedbanner.js).
if (typeof stoppedBannerStart === "function") stoppedBannerStart();
// Each session row's CPU and memory line (#130): its own 30 s poll of /api/resources (resline.js).
if (typeof resStart === "function") resStart();
// The person's other CuliBox machines above the list: asked every 10 s while the page shows (servers.js).
if (typeof srvStart === "function") srvStart();

// signalAttention pushes the blocked/done state to the tab title and favicon: the part of the
// signal you see without looking at the page (titleState, notifymodel.js). Runs on every
// session poll, successful or not (a failed one moves sys), AND from initEnv's title refresh
// (which can land before the first poll resolves), so it touches title/favicon only.
// Notifications are gated on an actual session list and live in notifyTransitions, called
// separately by refreshSessions. The favicon href (a data: URI, because static icons sit
// behind auth) is swapped only when the icon state changes, so a steady state costs no reload.
let faviconIcon = null;
function signalAttention() {
  const st = titleState(lastSessions, sys, window.__envLabel || "", Date.now());
  if (document.title !== st.title) document.title = st.title;
  if (st.icon !== faviconIcon) {
    const link = $("favicon");
    if (link) link.href = faviconSvg(st.icon);
    faviconIcon = st.icon;
  }
  if (typeof sysBannerSync === "function") sysBannerSync();
}

// notifyTransitions turns one successful /api/sessions poll into OS notifications (#177): the pure
// rule table (notifyStep, notifymodel.js) says what to announce, this part only reads the world
// (prefs, focus, permission, the ids this client ended) and builds the notifications. State
// advances on every call, so a switch turned on later never replays old events. Quiet when the
// master switch is off, the tab is focused, or the browser has not granted permission.
// Accepted limit: Chrome throttles a tab hidden >5 min to ~1 timer/min, so this can lag up to
// ~60 s; no push channel is built for it.
//
// Called ONLY from refreshSessions, after a successful /api/sessions fetch, never from
// signalAttention/initEnv's title refresh and never on a fetch error path (a failed fetch must
// not announce "Ended"). `lastSessions` starts as `[]` before the first real fetch; the
// `sessionsLoaded` gate keeps that placeholder from seeding the state, and the first real poll
// only seeds (prev null).
let notifyPrev = null;
let sessionsLoaded = false;
// endedByMe: session ids this client ended or restarted (id -> ms), so its own End never
// announces "Ended". Kept 10 min per id (endedLive prunes).
const endedByMe = new Map();
// restartedByMe: ids whose restart succeeded; their endedByMe mark ends once a poll sees them live.
const restartedByMe = new Set();
// notifyShown: the ask notifications this page made (tag -> Notification), so one can be closed when
// its ask is answered or the session goes idle. Finished and ended notes are not kept here.
const notifyShown = new Map();
function notifyOpen(note) {
  try { window.focus(); } catch (_) {}
  if (note.sid) {
    // The title of a cause note can be "CuliBox": the tab is named after the session.
    const sess = (lastSessions || []).find((s) => s.id === note.sid);
    openTerminal(note.sid, (sess && sess.name) || note.sid, { agent: true });
  } else if (document.documentElement.classList.contains("sidebar-hidden")) {
    toggleSidebar(); // a batch has no one session: show the list
  }
}
function notifyTransitions() {
  if (!sessionsLoaded || !Array.isArray(lastSessions)) return;
  const now = Date.now();
  const prefs = Object.assign(readPrefs(), { master: notifyWanted() });
  const st = notifyStep(notifyPrev, lastSessions, {
    now, focused: document.hasFocus(), prefs, endedByMe: endedLive(endedByMe, now),
  });
  notifyPrev = st.next;
  endedClearRestarted(endedByMe, restartedByMe, lastSessions);
  // An ask that is over takes its notification down (Notification Centre keeps it otherwise). This
  // needs no permission check: it only closes objects this page made. Focus and the switches do not
  // matter here either: they decide what may be shown, not what may be removed.
  closeNotes(notifyShown, st.close);
  if (!st.notes.length) return;
  if (typeof Notification === "undefined" || Notification.permission !== "granted") return;
  deliverNotes(st.notes, Notification, notifyOpen, notifyShown);
}

// notifyPerm: what the browser says about notifications ("unsupported" when it has no Notification at all).
function notifyPerm() {
  return typeof Notification === "undefined" ? "unsupported" : Notification.permission;
}

// notifyMono appends `text` to `parent` as text nodes, with the parts named in `mono` (in the order they occur in
// the text) as machine text. Text only, never markup: the page's own origin is in some of these strings.
function notifyMono(parent, text, mono) {
  let rest = text;
  for (const m of mono || []) {
    const i = rest.indexOf(m);
    if (i < 0) continue;
    if (i > 0) parent.appendChild(document.createTextNode(rest.slice(0, i)));
    const span = document.createElement("span");
    span.className = "mono";
    span.textContent = m;
    parent.appendChild(span);
    rest = rest.slice(i + m.length);
  }
  if (rest) parent.appendChild(document.createTextNode(rest));
}

// paintNotifyWhy fills the Alerts row's reason (#notify-why) from notifyRowCopy (attention.js): one line under the
// switch, or, for a state with a way out, a paragraph, the steps (under a heading when the copy has one) and, when
// the browser can be asked again, Check again (`onAgain`). Frame M8.1. With `fold` (the desktop), a state that cannot be
// turned on is its one sentence, and the paragraph and steps are behind "How to enable", which stays open over a repaint.
function paintNotifyWhy(why, copy, onAgain, link, fold) {
  const was = why.querySelector(".notify-enable");
  const open = !!(was && was.open);
  why.textContent = "";
  if (!copy.para) {
    why.classList.remove("notify-block");
    why.textContent = copy.helper;
    return;
  }
  why.classList.add("notify-block");
  const el = (tag, cls) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    return n;
  };
  const short = fold && copy.short;
  let detail = why;
  if (short) {
    const line = el("p", "t-sm");
    line.textContent = copy.short;
    why.appendChild(line);
    detail = el("details", "notify-enable");
    detail.open = open;
    const sum = el("summary", "t-sm w-600");
    sum.textContent = "How to enable";
    detail.appendChild(sum);
    why.appendChild(detail);
  }
  const para = el("p", "t-sm muted");
  notifyMono(para, short ? copy.detail : copy.para, copy.paraMono);
  detail.appendChild(para);
  const list = el("ul", "notify-steps t-sm");
  for (const step of copy.steps) {
    const li = el("li", step.lead ? "" : "muted");   // a list with no lead words is muted whole, bullets too (§E3 a)
    if (step.lead) {
      const lead = el("span", "w-500");
      lead.textContent = step.lead;
      li.appendChild(lead);
      li.appendChild(document.createTextNode(" "));
    }
    const body = el("span", "muted");
    // `link` (desktop only): the words of the step that name HTTPS are the remote-access guide's link; the step's text is unchanged.
    const at = link ? step.text.indexOf(link.phrase) : -1;
    if (at >= 0) {
      notifyMono(body, step.text.slice(0, at), []);
      const a = el("a", "link");
      a.textContent = link.phrase;
      a.href = link.href;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      body.appendChild(a);
      notifyMono(body, step.text.slice(at + link.phrase.length), step.mono);   // the machine text of this step follows the phrase
    } else {
      notifyMono(body, step.text, step.mono);
    }
    li.appendChild(body);
    list.appendChild(li);
  }
  if (copy.heading && !short) {
    const how = el("div", "notify-how");
    const h = el("span", "t-sm w-600");
    h.textContent = copy.heading;
    how.appendChild(h);
    how.appendChild(list);
    why.appendChild(how);
  } else {
    detail.appendChild(list);
  }
  if (copy.checkAgain) {
    const wrap = el("div");
    const b = el("button", "btn btn-sm");
    b.type = "button";
    b.textContent = "Check again";
    b.onclick = onAgain;
    wrap.appendChild(b);
    why.appendChild(wrap);
  }
}

// notifyPrefRow: one switch of the Alerts block (a kit .check with the title and its help under it) for the pref `name`,
// stored through writePref (notifymodel.js) as soon as it is clicked. Text nodes only.
function notifyPrefRow(name, prefs) {
  const def = NOTIFY_PREF_ROWS[name];
  const lab = document.createElement("label");
  lab.className = "check notify-pref";
  const box = document.createElement("input");
  box.type = "checkbox";
  box.className = "check-box";
  box.dataset.pref = name;
  box.checked = !!prefs[name];
  box.onchange = () => {
    writePref(name, box.checked);
    // The switch click is itself a user gesture: it may create or resume the audio context now, so the first blip is not lost.
    if (name === "chime" && typeof chimeGesture === "function") { if (box.checked) chimeGesture(); else chimeSync(false); }
  };
  const txt = document.createElement("span");
  txt.className = "opt-card-title";
  const t = document.createElement("span");
  t.className = "t-md";
  t.textContent = def.title;
  const h = document.createElement("span");
  h.className = "t-sm muted";
  h.textContent = def.help;
  txt.appendChild(t);
  txt.appendChild(h);
  lab.appendChild(box);
  lab.appendChild(txt);
  return lab;
}

// notifyAlertsSection builds, once, the desktop's Alerts section (frame M8.1, DD A2/B6): a title, the always-on note under it, and a card
// of rows on a label column. The master switch and its reason (#notify-toggle's label, #notify-why) move into the Notifications row
// (ids kept, so initNotifyToggle still finds them); what is left of the size card's Alerts row is hidden by desktop.css. Desktop only:
// the phone hides that row and never builds this.
function notifyAlertsSection(row, cb, why) {
  let sec = document.getElementById("alerts-section");
  if (sec) return sec;
  const el = (tag, cls, text, id) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (id) n.id = id;
    if (text) n.textContent = text;
    return n;
  };
  sec = el("section", "alerts-section", "", "alerts-section");
  const head = el("div", "alerts-head");
  head.appendChild(el("h2", "section-title", "Alerts"));
  head.appendChild(el("p", "notify-note t-sm muted", NOTIFY_ALWAYS_ON));
  if (isSafariUA(typeof navigator !== "undefined" ? navigator.userAgent : "")) head.appendChild(el("p", "notify-browser t-sm muted", NOTIFY_SAFARI));
  sec.appendChild(head);
  const card = el("div", "card alerts-card");
  const rowN = el("div", "alerts-row", "", "alerts-row-n");
  rowN.appendChild(el("span", "alerts-lbl t-md w-500", "Notifications"));
  const col = el("div", "alerts-col", "", "alerts-col");
  const holder = cb.parentNode;
  col.appendChild(holder && holder.classList && holder.classList.contains("notify-opt") ? holder : cb);
  col.appendChild(why);
  col.appendChild(el("div", "notify-more", "", "notify-more"));
  rowN.appendChild(col);
  rowN.appendChild(el("div", "alerts-act", "", "alerts-act"));
  card.appendChild(rowN);
  card.appendChild(el("div", "alerts-rest", "", "notify-rows"));
  sec.appendChild(card);
  const fsCard = row.parentNode;
  if (fsCard && fsCard.parentNode) fsCard.after(sec);
  else if (fsCard) fsCard.appendChild(sec);
  return sec;
}

// paintNotifyMore draws the rest of the Alerts section (desktop only), repainted on every initNotifyToggle: with the master on, the
// Blocked / Done / Ended rows (the Firefox note under Blocked) and the Send test result in the Notifications row, Send test in its
// third column, then the Message text row; the chime row in every state ("Sound"; on an http page (a) it is the row "Meanwhile, in this
// tab", after the how-to-enable list, the only sound a background tab can make there). `state` is notifyAvailability's, `on` is the master.
// (The remote-access link is built with the how-to step itself, by paintNotifyWhy.)
function paintNotifyMore(row, state, on) {
  const cb = $("notify-toggle"), why = $("notify-why");
  const sec = notifyAlertsSection(row, cb, why);
  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text) n.textContent = text;
    return n;
  };
  const more = document.getElementById("notify-more"), act = document.getElementById("alerts-act"), rest = document.getElementById("notify-rows");
  more.textContent = "";
  act.textContent = "";
  rest.textContent = "";
  const prefs = readPrefs();
  const line = (label, labelCls, ...children) => {
    const r = el("div", "alerts-row");
    r.appendChild(el("span", labelCls, label));
    const c = el("div", "alerts-col");
    for (const ch of children) c.appendChild(ch);
    r.appendChild(c);
    r.appendChild(el("div", "alerts-act"));
    rest.appendChild(r);
  };
  if (state === "ready" && on) {
    const group = el("div", "notify-classes");
    group.setAttribute("role", "group");
    group.setAttribute("aria-label", "Notify me about");
    group.appendChild(notifyPrefRow("block", prefs));
    group.appendChild(el("p", "notify-ff t-sm muted", NOTIFY_FIREFOX));
    group.appendChild(notifyPrefRow("done", prefs));
    group.appendChild(notifyPrefRow("ended", prefs));
    more.appendChild(group);
    const status = el("p", "notify-status t-sm muted");
    status.setAttribute("role", "status");
    more.appendChild(status);
    const btn = el("button", "btn btn-sm", "Send test");
    btn.type = "button";
    btn.onclick = () => {
      // The same builder as the real ones (notifymodel.js deliverNotes); a click on this one only closes it.
      const note = { title: "CuliBox", body: "Test notification", tag: "ab:test", options: { tag: "ab:test" } };
      status.textContent = deliverNotes([note], typeof Notification === "undefined" ? null : Notification, null) ? NOTIFY_TEST_SENT : NOTIFY_TEST_NOTHING;
    };
    act.appendChild(btn);
    line("Message text", "alerts-lbl t-md w-500", notifyPrefRow("message", prefs));
  }
  if (state === "insecure") line("Meanwhile, in this tab", "alerts-lbl t-sm w-600", notifyPrefRow("chime", prefs));
  else line("Sound", "alerts-lbl t-md w-500", notifyPrefRow("chime", prefs));
  return sec;
}

// initNotifyToggle wires Settings → Appearance → Desktop notifications: the switch, and the reason under it that
// says why it is off and how to turn it on (F39/F47; wording from frame M8.1, attention.js notifyRowCopy). It
// re-reads the browser's permission on every call: Settings opening, Check again, and each answer to the prompt.
// `refused`: the prompt just closed without a permission, so its line replaces the helper this once.
function initNotifyToggle(refused) {
  const cb = $("notify-toggle"), why = $("notify-why");
  if (!cb || !why) return;
  const perm = notifyPerm();
  const avail = notifyAvailability(window.isSecureContext, perm);
  cb.disabled = !avail.enabled;
  cb.checked = avail.enabled && notifyChecked(notifyWanted(), perm);
  const copy = notifyRowCopy(avail.state, cb.checked, window.location.origin, perm, globalThis.listensOnLoopback === true);
  if (refused && avail.state === "ready") copy.helper = "Permission was not granted, so notifications stay off.";
  paintNotifyWhy(why, copy, () => {
    initNotifyToggle();
    // The button that took the press was redrawn or is gone: keep the keyboard on its successor, or on the switch it unlocked.
    const next = why.querySelector(".btn") || (cb.disabled ? null : cb);
    if (next) next.focus();
  }, drawerDesktop() ? { phrase: REMOTE_ACCESS_PHRASE, href: REMOTE_ACCESS_DOC } : null, drawerDesktop());
  if (drawerDesktop()) paintNotifyMore($("fsrow-alerts"), avail.state, cb.checked);
  cb.onchange = async () => {
    if (!cb.checked) { setNotifyWanted(false); initNotifyToggle(); return; }
    let p = "denied";
    try { p = await Notification.requestPermission(); } catch (_) {}
    setNotifyWanted(p === "granted");
    initNotifyToggle(p !== "granted");
  };
}

// Returns the live session list, or null if the request failed: the boot-time
// restore must be able to tell "the server says there are none" (a valid answer:
// restore nothing) from "the server could not be asked" (retry, restore nothing
// yet). An empty array is the former.
//
// Plan 7 final review I2: the fetch has a deadline (SESSIONS_DEADLINE_MS, under the 12 s offline rule) so a
// half-open connection becomes a recorded failed poll instead of hanging forever, and only one is in flight.
// refreshSessions() keeps its contract (the promise resolves after a list fetched NOW): with none pending it
// starts one; with one pending (it may predate the caller's change) it returns ONE shared follow-up that runs
// when the pending one settles. The 3 s tick (sessionsTick) just skips while one is pending.
const SESSIONS_DEADLINE_MS = 10000;
let sessionsInflight = null;
let sessionsFollow = null;
function sessionsStart() {
  const p = refreshSessionsRun().finally(() => { if (sessionsInflight === p) sessionsInflight = null; });
  sessionsInflight = p;
  return p;
}
function refreshSessions() {
  if (!sessionsInflight) return sessionsStart();
  if (!sessionsFollow) {
    sessionsFollow = sessionsInflight.catch(() => {}).then(() => { sessionsFollow = null; return sessionsStart(); });
  }
  return sessionsFollow;
}
function sessionsTick() { if (!sessionsInflight) refreshSessions(); }
async function refreshSessionsRun() {
  const ul = $("sessions");
  // holdList: an in-progress inline rename or a focused peek reply is a live
  // <input> INSIDE this list, and rebuilding the list removes that node from
  // the document — which fires a native, synchronous blur and drops the
  // operator's cursor mid-keystroke.
  //
  // The guard used to sit at the top of this function and skip the whole poll.
  // That protected the input, but it also froze every other thing the poll
  // drives — activity dots, per-tab usage, the session count, the status line,
  // and lastSessions (which the palette reads) — with nothing on screen saying
  // the control plane had stopped. A rename commits within seconds; a reply box
  // can hold focus for as long as the operator thinks, or walks away. A frozen
  // green "working" dot on a crashed agent is a defect this codebase has fixed
  // once already, so it must not come back through the reply box.
  //
  // So: always fetch, always push activity/usage/count/status, and skip ONLY
  // the DOM rebuild. Every replaceChildren on `ul` below is guarded, and each
  // is checked SYNCHRONOUSLY at the moment of the rebuild — after the await,
  // never before it. Nothing but a rebuild can clear replyFocused (it is set
  // and cleared by the input's own focus/blur), so the flag cannot have gone
  // stale between the check and the call: the check and the call are adjacent
  // statements with no await between them.
  //
  // A held list can briefly go on showing an ask card whose command already
  // changed underneath it (the DOM rebuild that would collapse it — see
  // staleExpanded above — is exactly what's being skipped); a stray Yes/No
  // click on it is still safe, because sendAnswer hashes the STALE ask_full it
  // has on hand and the server's own hash/memo gate (ask_sha256 mismatch ->
  // 409) refuses it rather than answering the wrong prompt.
  // A focused store passphrase field holds the rebuild too (store.js): a poll
  // must not tear down the form mid-keystroke.
  const holdList = () => editing || replyFocused || storeUnlockFocused();
  let sessions;
  try {
    sessions = await api("/api/sessions", { signal: deadlineSignal(SESSIONS_DEADLINE_MS) });
    // It was asked for before a restart this page knows of already: once more, or the page would go back to the old session.
    if (typeof seatListOld === "function" && Array.isArray(sessions) && seatListOld(sessions)) sessions = await api("/api/sessions", { signal: deadlineSignal(SESSIONS_DEADLINE_MS) });
  } catch (e) {
    // R27: on the desktop, once a list has loaded, a failed poll keeps the last-known rows (the banner says "the list
    // below is from then"; sess-stale marks them). Before the first list, and always on the phone, the "Error: ..." line.
    const keepRows = sessionsLoaded && !mobileActive(window.innerWidth);
    if (!keepRows && !holdList()) ul.replaceChildren(emptyLi("Error: " + e.message));
    sysPollFailed(e);
    signalAttention();
    return null;
  }
  // A null/odd body is not a list: keep the last real one and announce nothing (an empty list would end everything).
  // It is a failed poll for the offline escalation (R18), not a sign-out: a 200 with a frozen list must not read as live.
  if (!Array.isArray(sessions)) { sysPollFailed(null); signalAttention(); return null; }
  sysPollOk();
  lastSessions = sessions;
  sessionsLoaded = true;
  if (typeof seatSync === "function") seatSync(lastSessions); // before anything below reads what is kept by session id
  if (typeof keptAsk === "function") keptAsk();
  noteReturns(lastSessions);
  if (typeof chOnSessions === "function") chOnSessions(lastSessions); // a return that ended moves the Came home count
  if (typeof psOnSessions === "function") psOnSessions(); // a session that ended is a past one
  if (tabsLearnWhere(lastSessions)) dockTreeResync();
  if (typeof seenSync === "function") seenSync(true); // before the list is painted, and while it is held too
  // The stored review marks are read once, from the first real list: a mark of a session the list does not name is dropped.
  if (typeof reviewMarksLoad === "function") reviewMarksLoad(sessions.map((s) => s && s.id).filter(Boolean));
  // The stored notes likewise (editornotes.js): notesLoad drops the notes of every session the list does not name.
  if (typeof notesLoad === "function") notesLoad(sessions.map((s) => s && s.id).filter(Boolean));
  // The review bars say "Paste to <session>" and may or may not act on the session's state, which this list just changed.
  if (typeof reviewBarRender === "function") reviewBarRender();
  if (typeof pageBarRender === "function") pageBarRender(); // the answer bar of an agent's page, for the same reason
  if (typeof srvPaintSelf === "function") srvPaintSelf(lastSessions); // this machine's own row in the Servers block
  refreshEmptyState();
  // The Files drawer reads the list (box tier, workspace): at a boot restore
  // it opened before the list was here.
  if (drawerState.open === "files" && typeof drawerPaint === "function") drawerPaint();
  // The header's chip draws the session's dot and name from the same list.
  if (drawerState.open) paintDrawerHead();
  // A pinned session that has ended is unpinned, and the dock and its tree follow focus again (dockFollow).
  drawerPinCheck();
  // A dock whose session has left the list follows a listed session in focus, or closes (Mac run 2026-11-30).
  drawerGoneCheck();
  // The focused session's account can only be known once the list is here.
  syncRateLimitsAccount();
  // A card's expanded state (and its cached full text) belongs to it needing
  // you, not to the session forever — drop both once the session is no longer
  // waiting, so reopening it later (a fresh "needs you") starts collapsed. An
  // ask whose full command changed also collapses: the new prompt has not been
  // read, so its Yes/No must not stay one click away.
  if (cardExpanded.size) {
    const byId = new Map(lastSessions.map((s) => [s.id, s]));
    for (const id of Array.from(cardExpanded)) {
      if (staleExpanded(byId.get(id), cardAskSeen.get(id))) {
        cardExpanded.delete(id); cardPeekCache.delete(id); cardAskSeen.delete(id);
      }
    }
  }
  pruneSSO();
  pruneSSODone();
  pruneReplyFlash();
  pruneKept();
  signalAttention();
  notifyTransitions();
  if (sessionsLoaded && Array.isArray(lastSessions)) chimeTransitions();
  attnChipSync();
  if (typeof stoppedBannerSync === "function") stoppedBannerSync();
  // Push each session's activity onto its open terminal tab (a different axis
  // from the tab's connection status). setActivity is a no-op when unchanged, so
  // this only re-renders a bar whose dot actually moved.
  // A session that needs you for a non-activity reason (an expired AWS sign-in)
  // reads "waiting" on its tab too, so the tab dot, the chip strip and the pane's
  // amber frame (chipmodel.js, tabs.js) follow needsYou without each knowing why.
  // The tab also carries tabNeedWhy so its dot says "AWS sign-in needed", not
  // "waiting for input", for an agent that is still working.
  const actById = new Map(lastSessions.map((s) => [s.id, needsYou(s) ? "waiting" : s.activity]));
  // detachedWhy: the same dot must not say "reconnecting" once the server gave up on a detached session (#484).
  const whyById = new Map(lastSessions.map((s) => [s.id, tabNeedWhy(s) || (typeof detachedWhy === "function" ? detachedWhy(s) : "")]));
  // A tab whose session has left the list (killed/pruned) would otherwise keep
  // its last dot — a stale green "working" on a dead agent. Fall back to "done".
  eachTerminal((t) => { t.setActivity(actById.has(t.id) ? actById.get(t.id) : "done", whyById.get(t.id) || ""); });
  // The tab strip keeps its AWS chip until told to rebuild: repaint it when a
  // grant, a drop or a lapsed window changes what it draws.
  const sessById = new Map(lastSessions.map((s) => [s.id, s]));
  eachTerminal((t) => { if (typeof t.setAwsSig === "function") t.setAwsSig(awsSig(sessById.get(t.id))); });
  // A pane parked on Reattach opens no socket of its own: this list is how it learns the session is back, or over (#484).
  eachTerminal((t) => { if (typeof t.learnConn === "function") t.learnConn(sessionConn(sessById.get(t.id))); });
  // Repaint every open pane's answer-strip control state (disabled/.off/title)
  // against the session list this poll just refreshed. setActivity above is a
  // no-op when activity is unchanged, so a pane whose replyable flag was
  // revoked (or that entered a tool call) while its activity stayed "waiting"
  // would otherwise never repaint until activity next moves — the strip would
  // keep looking answerable after the real gate had already closed. This is
  // paint-only (see Cell.repaintReply): it never rebuilds the strip or touches
  // the field's value, so a caret mid-reply is untouched. It intentionally does
  // NOT re-fetch /peek's pending flag — post() always re-fetches that itself
  // immediately before it actually sends, so a stale pending here only ever
  // makes a control look more open than it is, never less closed than reality.
  cells.forEach((c) => c.repaintReply());
  // An open Activity / Access view repaints from the same list (Cell.updateView).
  cells.forEach((c) => c.updateView());
  // Same treatment for the steer rail's composer, and for the same reason: it
  // re-gates, it never rebuilds, so a half-typed reply keeps its caret.
  if (typeof repaintSteerRail === "function") repaintSteerRail();
  // And for an open mobile reply sheet: reply_ready turns true a few seconds
  // after a turn ends, and the sheet must not need reopening to notice.
  if (repaintReplySheet) repaintReplySheet();
  // Per-window usage: fetch only for open terminal tabs whose session is still
  // listed (alive), and only when visible. 204 (non-claude / no transcript) →
  // null → no readout. A gone session keeps its last usage rather than blanking.
  if (!document.hidden) {
    eachTerminal((t) => {
      if (!actById.has(t.id)) return;
      api("/api/sessions/" + encodeURIComponent(t.id) + "/usage")
        .then((u) => t.setUsage(u))
        .catch(() => {});
    });
  }
  const cnt = $("sessions-count");
  if (cnt) cnt.textContent = String(lastSessions.length);
  renderRail48(); // the list changed
  paintSideElevated();
  updateStatusLine();
  renderCollapsedSummaries();
  // A menu whose session has left the list would act on a dead id. Only that
  // case closes it: the list is replaced under the menu constantly, and the
  // menu is built to survive exactly that.
  const openSid = sessionMenuId();
  if (openSid && !lastSessions.some((s) => s.id === openSid)) closeSessionMenu(false);
  // Everything above has already been pushed. Only the list rebuild waits.
  if (holdList()) return lastSessions;
  if (lastSessions.length === 0) { ul.replaceChildren(emptyLi("No sessions yet")); return lastSessions; }
  // The list reconciles by key (reconcile.js) so an unchanged row keeps its node, and any focus inside it. The
  // phone paints the same list as the desktop (rows in their own flavour). holdList above guards it: a focused
  // input must not even be re-rendered.
  const rowById = deskListPaint();
  const reopen = lastSessions.find((s) => s.id === openPeekId);
  if (reopen) {
    const li = rowById.get(reopen.id);
    // A desktop compact row has no peek: its sub-line opens the session.
    const isCard = !!(li && (li.classList.contains("dcard") || li.classList.contains("drow")));
    if (li && li.isConnected && !isCard && !peekRowFor(li)) togglePeek(li, reopen);
    else if (!li || !li.isConnected || isCard) openPeekId = null;
  }
  syncSelectedRow();
  return lastSessions;
}

// --- spawn / kill ------------------------------------------------------------
let profiles = [];
// pfSchema: the profile schema this page was loaded with (see schemaPin). The server appends it to
// profileform.js, so it comes from the same response as the form's code; /api/meta does not pin.
const pfSchema = schemaPin();
pfSchema.pin(globalThis.PROFILE_SCHEMA_BAKED); // a global the server defines (no value when profileform.js was not served by it)
// profilesLoaded distinguishes "the server has no profiles" from "we could not
// ask". Without it, one transient failure at boot leaves the primary spawn
// button disabled under a caption that blames the config, and in dev, `air`
// restarts the daemon under an open tab routinely. Retries once, like initEnv.
let profilesLoaded = false;
// Resolves true once profiles[] reflects the server, false when it could not be
// fetched (profiles[] is then left as it was). The spawn dialog and saveProfile
// both need to tell those apart.
async function loadProfiles(retry = true) {
  try {
    // A stalled response must not hang openSpawnDialog, which awaits this: a
    // timeout is just a failed refresh.
    profiles = (await api("/api/profiles", { signal: deadlineSignal(5000) })) || [];
    profilesLoaded = true;
    notHomeToasts();
    // replaceChildren resets a <select> to its first option, so a refetch while
    // the user has a profile picked would silently switch it.
    const prev = $("agent").value;
    // The select keeps the two groups the New session list draws (the phone's Start from): options inside <optgroup>s.
    const groups = pfGroups(profiles, window.HOME_DIR || "");
    $("agent").replaceChildren(...[[PF_PROJECTS, groups.projects], [PF_TEMPLATES, groups.templates]].filter(([, list]) => list.length).map(([label, list]) => {
      const og = document.createElement("optgroup");
      og.label = label;
      og.append(...list.map((p) => {
        const o = document.createElement("option");
        o.value = p.name; o.textContent = p.name;
        return o;
      }));
      return og;
    }));
    if (profiles.some((p) => p.name === prev)) $("agent").value = prev;
    if (globalThis.spawnResume) spawnResumeHold();
    renderProfileSeg();
    renderOptions();
    renderProfileList();
    // The editor's list follows the refetch (a return can land while it is open).
    if (selectedProfile) renderPfNotHome(selectedProfile);
    if (typeof chProfiles === "function") chProfiles();
    refreshEmptyState();
    return true;
  } catch (_) {
    if (retry) setTimeout(() => loadProfiles(false), 2000);
    return false;
  }
}
function currentProfile() {
  return profiles.find((p) => p.name === $("agent").value);
}
// R29 (#414): spawnValuesOf is the project whose saved values the New session form's account and option controls show: the project
// Start runs (spawnSyncValues). renderOptions sets it. spawnAcctTouched: the user changed the account select since the dialog opened
// or another profile was picked, so that pick is this run's own and is kept when the project changes.
let spawnValuesOf = "";
let spawnAcctTouched = false;
// spawnAdoptProfile: the copy dialog made a new profile and the New session dialog is to start it. refreshProfilesQuiet rebuilt the
// profile list but not #agent, so the option is added here and picked. No change event: its handler runs renderOptions, which would
// reset the option picks the user made in this dialog; the seg, the list and the cards are redrawn directly. The next loadProfiles
// rebuilds the select from the list as usual. That is right for a profile the dialog just made (a duplicate of the one in the form).
// `pick` (the Use button's: a profile that already existed and may differ): the change event is fired too, exactly as if the user had
// picked the profile in the form, so its options, tier, account and preview replace the previous profile's.
function spawnAdoptProfile(name, pick) {
  const sel = $("agent");
  if (!sel || !name) return;
  if (!Array.from(sel.options).some((o) => o.value === name)) {
    const o = document.createElement("option");
    o.value = name; o.textContent = name;
    // Into the group pfKind puts it in (a profile the copy dialog made has a folder: a Project), never beside the optgroups.
    const prof = profiles.find((p) => p.name === name);
    const label = prof && pfKind(prof, window.HOME_DIR || "") === "template" ? PF_TEMPLATES : PF_PROJECTS;
    let og = Array.from(sel.querySelectorAll("optgroup")).find((g) => g.label === label);
    if (!og) {
      og = document.createElement("optgroup");
      og.label = label;
      if (label === PF_PROJECTS) sel.prepend(og);
      else sel.append(og);
    }
    og.append(o);
  }
  sel.value = name;
  renderProfileSeg();
  renderSpawnPlist();
  renderTierPick();
  if (pick === true) sel.dispatchEvent(new Event("change"));
}
// renderProfileSeg keeps the segmented Profile control (D5) in sync with the
// canonical <select id="agent">: every other reader (currentProfile, the
// spawn request's own req.agent, syncRuntimeField/applyProfileCwd) still goes
// through #agent unchanged, so the seg only ever WRITES agent.value and
// dispatches 'change' — it never becomes a second source of truth. Above
// profileFitsAsSeg's threshold (tier.js) the seg would wrap or overflow the
// 580px dialog, so the fallback is the plain <select>, matching the profile
// editor's own <=4 seg threshold (renderPfOptions) — a product-owner decision,
// not a graceful-degradation afterthought.
function renderProfileSeg() {
  const seg = $("agent-seg"), sel = $("agent");
  if (!seg || !sel) return;
  seg.hidden = !profileFitsAsSeg(profiles.length);
  sel.hidden = !seg.hidden;
  if (!seg.hidden) {
    buildSeg(seg, profiles.map((p) => ({ value: p.name, label: p.name })), sel.value, (v) => {
      sel.value = v;
      sel.dispatchEvent(new Event("change"));
    });
  }
  renderSpawnPlist(); // the desktop dialog's profile list (spawnpanel.js); a no-op on mobile
}
// D5 routes the Effort enum into its own slot beside Containment; every other
// profile option (Model, Bypass permissions) stays in the Advanced group
// below. Matched by key, not position, so a profile that reorders its options
// still lands Effort in the right slot — "effortLevel" covers the same key
// bundle/settings.go's allowlist already reads under that spelling.
function isEffortOptionKey(key) {
  return key === "effort" || key === "effortLevel";
}
// renderOptions builds a toggle per option the selected profile exposes:
// checkbox for bool, a .seg for a <=5-choice enum (mirrors renderPfOptions,
// which stops at <=4 — the spawn dialog's own enums, notably Effort's five
// choices, are one wider on purpose; seeing the alternatives beats saving the
// space a select would), a plain select for anything wider. Pre-set to the
// profile's default. Effort's row goes into #effort-slot (D5's row beside
// Containment); every other option's row goes into #options (the Advanced
// group) — getOptions() below reads both by [data-key], not by container, so
// nothing is lost by living in a different slot.
function renderOptions(src) {
  let p = src || currentProfile();
  if (globalThis.spawnResume) p = spawnResumeOptions(p);
  spawnValuesOf = p ? p.name : ""; // R29: the controls now hold this project's values
  const opts = (p && p.options) || [];
  const effortRows = [], advRows = [];
  const deskModelSlot = drawerDesktop();
  // The older bypass bool (#342) is shown as Permission mode: Bypass, not as a checkbox of its own: the server names its key, and
  // its row is left out. The seg starts on Bypass while no permission_mode is stored (the profile's default then still applies).
  const legacyKey = (p && p.legacy_bypass_key) || "";
  const legacyOpt = legacyKey ? opts.find((x) => x.key === legacyKey) : null;
  for (const o of opts) {
    if (legacyKey && o.key === legacyKey) continue;
    const row = document.createElement("div");
    row.className = "opt";
    const lbl = document.createElement("label");
    lbl.textContent = o.label || o.key;
    let ctrl;
    const isMode = o.key === PERM_MODE_KEY;
    // Only a legacy bool that is ON reads as Bypass: the server names the key whatever its value (a stored false included).
    const legacyStart = isMode && legacyKey !== "" && !!legacyOpt && legacyOpt.value === true && !o.value;
    const startValue = legacyStart ? BYPASS_MODE : (o.value || "");
    const optText = (c) => (isMode ? permModeLabel(c) : c);
    // Desktop: Model sits beside Effort ("Model · effort", spec 5.6) as a select,
    // which is as narrow as the model name rather than a seg of long names.
    const deskModel = deskModelSlot && o.key === "model" && o.type !== "bool";
    // An option that takes a typed value (the Model) is always a select ending in "Other...", at any choice count: a seg has no room
    // for a field, and the list is not the whole answer (spawnform.js optSelectWithCustom).
    const custom = o.type !== "bool" && optAllowsCustom(o);
    if (o.type === "bool") {
      ctrl = document.createElement("input");
      ctrl.type = "checkbox";
      ctrl.checked = o.value === true;
      lbl.htmlFor = "opt-" + o.key;
      // touched (R29): the user's own pick for this run, kept when the project Start runs changes (spawnSyncValues).
      ctrl.onchange = () => { ctrl.dataset.touched = "1"; syncSpawnExtras(false); }; // the bypass warning reads it
    } else {
      const choices = o.choices || [];
      if (custom) {
        // A value that is not a choice opens on Other... with the field filled; with no value the agent's own default is the first entry.
        const pick = optSelectWithCustom(o, startValue, {
          none: startValue ? undefined : "(agent default)", fieldId: "opt-" + o.key + "-custom",
          onChange: () => { pick.dataset.touched = "1"; if (typeof syncSpawnGate === "function") syncSpawnGate(); },
        });
        ctrl = pick;
        lbl.htmlFor = "opt-" + o.key;
      } else if (!deskModel && choices.length > 0 && choices.length <= 5) {
        ctrl = document.createElement("div");
        ctrl.className = "seg";
        const seg = ctrl;
        buildSeg(seg, choices.map((c) => ({ value: c, label: optText(c) })), startValue, () => { seg.dataset.touched = "1"; if (isMode) syncSpawnExtras(false); });
        // A seg needs the row's full width, not half of it beside a label —
        // see #options .opt.opt-seg in app.css.
        row.className = "opt opt-seg";
      } else {
        ctrl = document.createElement("select");
        // A profile without a default for this enum (#35) starts on the agent's
        // own default: blank is sent, and the launcher adds no flag for it.
        if (!startValue) {
          const none = document.createElement("option");
          none.value = ""; none.textContent = "(agent default)";
          ctrl.appendChild(none);
        }
        for (const c of choices) {
          const co = document.createElement("option");
          co.value = c; co.textContent = optText(c);
          if (c === startValue) co.selected = true;
          ctrl.appendChild(co);
        }
        lbl.htmlFor = "opt-" + o.key;
        const pickList = ctrl;
        pickList.onchange = () => { pickList.dataset.touched = "1"; if (isMode) syncSpawnExtras(false); };
      }
    }
    ctrl.id = "opt-" + o.key;
    ctrl.dataset.key = o.key;
    ctrl.dataset.type = o.type;
    // A box-only option (tier "box") is hidden, and not sent, off a box: see syncCritRmRow and getOptions.
    if (o.tier) ctrl.dataset.tier = o.tier;
    if (legacyStart) {
      ctrl.dataset.legacy = "1";
      ctrl.dataset.legacyLabel = (legacyOpt && (legacyOpt.label || legacyOpt.key)) || legacyKey;
    }
    row.append(lbl, ctrl);
    // The typed-id field takes a line of its own under the select: the row wraps (the same .opt-note the lines below use).
    if (ctrl.customWrap) {
      row.append(ctrl.suggestLine, ctrl.customWrap);
      row.className = "opt opt-note";
    }
    // Lines under the control: what the choice does (the slot is redrawn on every pick), then, for the Claude rules, where it
    // came from. Each slot is a .opt-line (the critical-rm slot turns .warnbox when the in-place card makes it a danger).
    const slot = (name) => {
      const el = document.createElement("div");
      el.className = "opt-line";
      el.dataset.line = name;
      row.append(el);
      if (!row.className.split(" ").includes("opt-note")) row.className += " opt-note";
      return el;
    };
    if (isMode) {
      slot("mode");
      if (legacyStart) slot("legacy");
      if (p && p.bypass_args) slot("args").textContent = CRIT_RM_COPY.args;
    }
    if (o.key === CRIT_RM_KEY) {
      const detail = document.createElement("div");
      detail.className = "opt-detail";
      detail.textContent = CRIT_RM_COPY.detail;
      row.append(detail);
      slot("crit");
    }
    if (deskModel) effortRows.unshift(row);
    else (isEffortOptionKey(o.key) ? effortRows : advRows).push(row);
  }
  const effortSlot = $("effort-slot"), effortRow = $("effort-row");
  if (effortSlot) effortSlot.replaceChildren(...effortRows);
  // A profile without an Effort option (e.g. bash) leaves an empty grid cell
  // beside Containment otherwise — hide the row rather than show a gap. Same
  // reasoning for the Advanced group when a profile has no other options.
  if (effortRow) effortRow.style.display = effortRows.length ? "" : "none";
  $("options").replaceChildren(...advRows);
  const advGroup = $("spawn-adv");
  if (advGroup) advGroup.style.display = advRows.length ? "" : "none";
  syncCritRmRow();
  if (typeof syncSpawnGate === "function") syncSpawnGate(); // a stored id that does not fit holds Start
}
// getOptions reads every option's control by [data-key] across the WHOLE
// form, not just #options — Effort now lives in #effort-slot instead, and a
// control this stops reading from is a silently-dropped spawn field.
function getOptions() {
  const out = {};
  // A box-only option's row is hidden off a box; what is hidden is not sent (a host spawn that sent it is refused).
  const boxed = spawnWhere().runtime === "box";
  for (const ctrl of $("spawn").querySelectorAll("[data-key]")) {
    if (ctrl.dataset.tier === "box" && !boxed) continue;
    let v = optCtrlValue(ctrl);
    // The legacy rule: a profile that was Bypass through its older bool shows Bypass; left there it sends "" and the profile's
    // own default applies. Only another pick is sent, and it replaces the bool on the server.
    if (ctrl.dataset.legacy === "1" && v === BYPASS_MODE) v = "";
    out[ctrl.dataset.key] = v;
  }
  return out;
}
// optCtrlValue reads one option control as getOptions sends it: a checkbox's state, a seg's pick, a select's value.
function optCtrlValue(ctrl) {
  if (ctrl.dataset.type === "bool") return ctrl.checked;
  if (ctrl.classList.contains("seg")) return segValue(ctrl);
  if (ctrl.dataset.custom === "1") return optCustomValue(ctrl); // a typed id that does not fit is no value
  return ctrl.value;
}
// optCustomBlock: why Start (or the editor's Save) waits on an option that takes a typed value ("" for no reason): Other... is picked
// and its field is empty or holds text that is not an id. root: the form to read, the New session form by default. Read by
// syncSpawnGate and saveProfile; the field's own typing asks the gate again.
function optCustomBlock(root) {
  const form = root || $("spawn");
  if (!form) return "";
  for (const ctrl of Array.from(form.querySelectorAll('[data-custom="1"]'))) {
    const why = optCustomReason(ctrl);
    if (why) return why;
  }
  return "";
}
// dialogOptions: getOptions with the Permission mode the dialog SHOWS. An untouched legacy profile sends "" (the profile decides)
// while the seg reads Bypass, and the bypass decisions (the replies warning, the critical-rm row) follow what the seg reads.
function dialogOptions() {
  const out = getOptions();
  const mode = $("spawn").querySelector('[data-key="' + PERM_MODE_KEY + '"]');
  if (mode) out[PERM_MODE_KEY] = optCtrlValue(mode);
  return out;
}
// syncCritRmRow redraws what depends on the Permission mode and the card picked: the consequence line under Permission mode, and
// each box-only row (hidden off a box). The critical-rm row is also dimmed unless the run is in bypass, and its line follows the
// card: plain on a clone, the warnbox in place. Called after renderOptions, on every Permission mode pick (syncSpawnExtras),
// and by renderTierPick, which every card pick, seg change and workspace move goes through.
function syncCritRmRow() {
  const root = $("spawn");
  if (!root) return;
  const mode = root.querySelector('[data-key="' + PERM_MODE_KEY + '"]');
  if (mode) {
    const row = mode.parentNode;
    const v = optCtrlValue(mode);
    const set = (name, text) => {
      const el = row.querySelector('[data-line="' + name + '"]');
      if (!el) return;
      el.textContent = text;
      el.hidden = text === "";
    };
    const p = currentProfile();
    const def = p && Array.isArray(p.options) ? p.options.find((o) => o && o.key === PERM_MODE_KEY) : null;
    set("mode", permModeLineFor(v, def ? def.choices : undefined, p || {}));
    set("legacy", mode.dataset.legacy === "1" && v === BYPASS_MODE ? CRIT_RM_COPY.legacy(mode.dataset.legacyLabel || "") : "");
  }
  const where = spawnWhere();
  const bypass = effectiveBypass(currentProfile(), dialogOptions());
  for (const ctrl of root.querySelectorAll("[data-tier]")) {
    if (ctrl.dataset.tier !== "box") continue;
    const row = ctrl.parentNode;
    if (ctrl.dataset.key !== CRIT_RM_KEY) { row.hidden = where.runtime !== "box"; continue; }
    const view = critRmView(where, bypass);
    row.hidden = !view.show;
    ctrl.disabled = view.disabled;
    const line = row.querySelector('[data-line="crit"]');
    if (line) {
      line.className = view.strong ? "warnbox" : "opt-line";
      line.textContent = view.line;
    }
  }
}
// Switching profile re-derives everything that profile owns: its options AND the
// tier it runs under. Leaving the tier behind would show the previous profile's
// containment while naming this one.
$("agent").addEventListener("change", () => {
  if (globalThis.spawnResume && !spawnResumePicked()) return;
  spawnAcctTouched = false; // another profile: an account picked for the previous one is not this one's
  renderOptions();
  const carried = applySpawnCarry();
  syncRuntimeField();
  syncSpawnAccount(carried);
  applyProfileCwd();
  syncSpawnExtras(true);
  syncSpawnPreview();
  spawnSyncValues(true); // R29: when Start runs another project for this folder, its values over the ones just drawn
});

// applyProfileCwd overwrites the workspace picker with the selected profile's
// stored default_cwd. Unlike the old <select>-backed version, there is no
// tier-aware matching to do here any more: the field is free text, so the
// profile's path is simply the value.
// On the desktop the line under the field then says "From the profile" (the source).
// A profile without one keeps what the USER put in the field (typed, picked, a
// Duplicate's). What the dialog or the previous profile filled in is that profile's
// leftover, so the choice made at open is made again for this profile (spawnCwdChoice:
// its own last directory, else the tier's default): a host profile otherwise kept a
// box-owned copy's folder and the server refused the spawn.
function applyProfileCwd() {
  // A folder the group's + put there stays over a profile's default_cwd until the user changes it (spawnGroupHolds): the
  // help line says "From the <ws> group's +", and a silent move would contradict it.
  const p = currentProfile();
  if (!p) return;
  if (spawnGroupHolds({ source: spawnWsSource, prefill: spawnWsPrefill, cwd: getCwd(), text: $("spawn-ws-input").value })) return;
  if (!p.default_cwd) {
    const again = spawnCwdReselect({
      source: spawnWsSource, prefill: spawnWsPrefill, cwd: getCwd(), text: $("spawn-ws-input").value,
      profile: p, last: loadLastSpawn(), workspaces: workspacesCache, tier: spawnWhere().runtime || "", skipScratch: drawerDesktop(), configCwd,
    });
    if (!again) {
      // The folder stays (the user's), and it is no more the previous source's: the help line must stop claiming it.
      if (spawnWsSource === "profile" || spawnWsSource === "last" || spawnWsSource === "config") {
        spawnWsSource = "";
        if (spawnWsPicker && drawerDesktop()) spawnWsPicker.showIdleNote();
      }
      return;
    }
    setSpawnCwd(again.cwd, again.source);
    onSpawnCwdChanged();
    if (spawnWsPicker && drawerDesktop()) spawnWsPicker.showIdleNote();
    return;
  }
  setSpawnCwd(p.default_cwd, "profile");
  onSpawnCwdChanged();
  if (spawnWsPicker && drawerDesktop()) spawnWsPicker.showIdleNote();
}

// renderPfWorkspaceOptions builds the profile-editor working-dir picker for the
// profile's tier: a "(no default)" entry, the tier-filtered workspace roots, then
// a Custom-path escape hatch. `cwd` is the value to preselect (a profile's stored
// default_cwd, or the current pick when re-rendering after a Runtime change).
function renderPfWorkspaceOptions(cwd) {
  const sel = $("pf-cwd");
  if (!sel) return;
  const tier = segValue($("pf-runtime")) === "host" ? "host" : "box";
  const none = document.createElement("option");
  none.value = ""; none.textContent = "(no default)";
  const opts = [none, ...workspaceOptions(workspacesCache, tier).map((o) => {
    const el = document.createElement("option");
    el.value = o.value; el.textContent = o.label; el.disabled = o.disabled;
    return el;
  })];
  const custom = document.createElement("option");
  custom.value = "__custom__"; custom.textContent = "Custom path…";
  opts.push(custom);
  sel.replaceChildren(...opts);

  // Place the value: workspaceSelectionForCwd returns null for empty -> "(no default)".
  const pick = workspaceSelectionForCwd(workspacesCache, tier, cwd);
  const customInput = $("pf-cwd-custom");
  if (!pick) {
    sel.value = "";
    customInput.value = "";
  } else {
    sel.value = pick.value;
    customInput.value = pick.custom;
  }
  customInput.hidden = sel.value !== "__custom__";
}

// --- profile editor (structured create / edit / delete of runtime profiles) --
let optionDefs = [];
async function loadOptionDefs() {
  try { optionDefs = (await api("/api/options")) || []; } catch (_) {}
}
// optApplies mirrors config.OptionDef.AppliesTo: no bins → all agents; else match
// the bin or its basename. Keeps the editor's option list scoped to the agent.
function optApplies(o, bin) {
  if (!o.bins || o.bins.length === 0) return true;
  const base = (bin || "").split("/").pop();
  return o.bins.includes(bin) || o.bins.includes(base);
}
// buildSeg renders a segmented control into a container that already carries
// the .seg class, and reports the new value through onChange. The value lives
// on the container (see profileform.js) because buttons have no value of
// their own, and every reader goes through segValue rather than reaching for
// a button's class.
function buildSeg(el, choices, value, onChange) {
  el.replaceChildren(...choices.map((c) => {
    const b = document.createElement("button");
    b.type = "button";
    b.dataset.segvalue = c.value;
    b.className = c.danger ? "dgr" : "";
    b.textContent = c.label;
    b.onclick = () => { setSegValue(el, c.value); if (onChange) onChange(c.value); };
    return b;
  }));
  setSegValue(el, value);
  return el;
}
// Option definitions come from the daemon's config (GET /api/options), so the
// choice count is runtime data, not something knowable at build time. An enum
// that fits four segments with its leading "not set" renders as a .seg —
// seeing the alternatives beats saving the space a select would — and
// anything wider (the built-in Model) stays a plain <select> so it
// cannot overflow a narrow column. A bool option is always a checkbox.
// pfPermUnsetLabel: the empty entry of an enum. For Permission mode it says what an unset mode runs (#472), since this editor has no
// consequence lines: Manual where CuliBox adds it (spawnform.js permModeUnsetAsks), else what the args in the form (spawnform.js
// argsPermSrc: a Duplicate draft's or typed ones, not the saved profile's) or Claude Code decide. The pf-args input redraws it.
// An older bypass bool ticked in the form (current) also decides: the server passes its flag and adds no Manual
// (config.UnsetModeAsksFirst); ticking it redraws too.
function pfPermUnsetLabel(o, current) {
  if (!o || o.key !== "permission_mode" || typeof permModeUnsetAsks !== "function") return "(not set)";
  const bin = $("pf-bin") ? $("pf-bin").value.trim() : "";
  if (typeof isLegacyBypassDef === "function" && (optionDefs || []).some((d) => isLegacyBypassDef(d) && optApplies(d, bin) && (current || {})[d.key] === true)) {
    return "(not set: Bypass, from an older setting)";
  }
  const argsEl = $("pf-args");
  const src = argsEl ? argsPermSrc(String(argsEl.value || "").split("\n").map((s) => s.trim()).filter(Boolean)) : {};
  if (src.bypass_args === true) return "(not set: Bypass, from its arguments)";
  if (src.mode_args === true) return "(not set: its arguments decide)";
  return permModeUnsetAsks(o.choices) ? "(not set: Manual, asks first)" : "(not set: Claude Code's default)";
}
function renderPfOptions(current, keepOpen) {
  current = current || {};
  // keepOpen (the command field's re-render, from readForm's values): a Model with Other... open and an empty field is not in those
  // values, so it is read from the controls on screen and drawn open again (the next Save is held for it, not "not set").
  const live = keepOpen === true ? optCustomOpenState($("pf-options")) : {};
  const bin = $("pf-bin").value.trim();
  $("pf-options").replaceChildren(...optionDefs.filter((o) => optApplies(o, bin)).map((o) => {
    const row = document.createElement("div");
    row.className = "frow";
    const col = document.createElement("div");
    col.className = "fcol";
    const lbl = document.createElement("label");
    let ctrl;
    if (o.type === "bool") {
      // A checkbox is its own label; it does not get a .flab above it.
      ctrl = document.createElement("input");
      ctrl.type = "checkbox";
      ctrl.checked = current[o.key] === true;
      lbl.textContent = o.label || o.key;
      // An older bypass bool decides what an unset Permission mode runs (pfPermUnsetLabel).
      if (typeof isLegacyBypassDef === "function" && isLegacyBypassDef(o)) ctrl.onchange = () => renderPfOptions(readForm().options, true);
    } else {
      lbl.className = "flab";
      lbl.textContent = o.label || o.key;
      const choices = o.choices || [];
      if (optAllowsCustom(o)) {
        // The defs come from GET /api/options, where the key is allow_custom (optAllowsCustom reads both shapes).
        const open = Object.prototype.hasOwnProperty.call(live, o.key);
        ctrl = optSelectWithCustom(o, open ? live[o.key] : typeof current[o.key] === "string" ? current[o.key] : "", { none: "(not set)", other: open, selectClass: "fld", fieldClass: "fld", fieldId: "pf-opt-" + o.key + "-custom" });
      } else if (choices.length > 0 && choices.length <= 3) {
        ctrl = document.createElement("div");
        ctrl.className = "seg";
        // A seg has no empty state: "not set" is how a picked value is cleared.
        buildSeg(ctrl, [{ value: "", label: "not set" }, ...choices.map((c) => ({ value: c, label: c }))], current[o.key] || "");
      } else {
        ctrl = document.createElement("select");
        ctrl.className = "fld";
        const none = document.createElement("option");
        none.value = ""; none.textContent = typeof pfPermUnsetLabel === "function" ? pfPermUnsetLabel(o, current) : "(not set)";
        ctrl.appendChild(none);
        for (const c of choices) {
          const co = document.createElement("option");
          co.value = c; co.textContent = c;
          if (current[o.key] === c) co.selected = true;
          ctrl.appendChild(co);
        }
      }
    }
    ctrl.dataset.optkey = o.key;
    ctrl.dataset.opttype = o.type;
    col.append(lbl, ctrl);
    if (ctrl.customWrap) {
      // The Model id label is a field label of this editor too (the same .flab as Model above it).
      const idLabel = ctrl.customWrap.querySelector("label");
      if (idLabel) idLabel.className = "flab";
      col.append(ctrl.suggestLine, ctrl.customWrap);
    }
    row.appendChild(col);
    return row;
  }));
}
// renderPfRuntime builds the "New session opens on" .seg: Box or Host (#414 spec §12). Which directories are
// selectable depends on the tier, and Save's caption depends on it too (see
// profileform.js's saveLabel), so both are re-derived the moment it changes —
// leaving either behind is how a workspace that voids the box, or a stale
// Save caption, gets left on screen. Host is off when New session opens the project on Box anyway (syncPfHostLock).
function renderPfRuntime(value) {
  const el = $("pf-runtime");
  buildSeg(el, [
    { value: "box", label: "Box" },
    { value: "host", label: "Host", danger: true },
  ], value || "box", (v) => {
    $("pf-runtime-warn").hidden = v !== "host";
    renderPfWorkspaceOptions(pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value));
    syncPfAccountWarn();
    syncEditorActions();
  });
  $("pf-runtime-warn").hidden = (value || "") !== "host";
  syncPfHostLock();
}
// syncPfHostLock: the project page's Host rule (#359, pfv-workspace.js pfwTierField): Host is off whenever the one preselect rule opens
// the project on Box anyway (profileform.js pfHostLock over its list row), with the reason (pfHostLockLine) under the seg and as the
// button's title. A draft (New, Duplicate) has no list row: Host is on. Run again after syncEditorActions' lock loop, which re-enables
// every seg button, so the two cannot disagree.
function syncPfHostLock() {
  const view = profiles.find((x) => x.name === selectedProfileName()) || null;
  const lock = view ? pfHostLock(view) : [];
  const why = lock.length ? pfHostLockLine(lock) : "";
  const host = Array.from($("pf-runtime").querySelectorAll("button")).find((b) => b.dataset.segvalue === "host");
  if (host) {
    if (why) {
      host.disabled = true;
      host.classList.add("off");
    }
    host.title = why;
  }
  $("pf-runtime-why").textContent = why;
  $("pf-runtime-why").hidden = !why;
}
// renderPfAccount fills the profile's Agent account select. The default
// account is value "" (a profile with no account stored). It paints from the
// cache at once — fillForm is synchronous and syncEditorActions runs right
// after — and, when the cache is empty, repaints once the fetch lands,
// keeping whatever the select holds by then. acctChoices keeps the profile's
// own account selectable even if the list does not carry it, so Save can
// never silently drop it.
function renderPfAccount(value) {
  paintPfAccount(value || "");
  if (!accountsCache.length) fetchAccounts().then(() => paintPfAccount($("pf-account").value));
}
function paintPfAccount(value) {
  const sel = $("pf-account");
  sel.replaceChildren(...acctChoices(accountsCache, value).map((n) => {
    const o = document.createElement("option");
    o.value = n === ACCT_DEFAULT ? "" : n;
    o.textContent = n === ACCT_DEFAULT ? "default (~/.claude)" : n;
    return o;
  }));
  sel.value = acctPickerValue(value);
  syncPfAccountWarn();
  paintPfImports();
}
// syncPfAccountWarn: a non-default account on the host tier is config kept
// apart, not a security boundary — say so where the choice is made.
function syncPfAccountWarn() {
  $("pf-account-warn").hidden = !($("pf-account").value && segValue($("pf-runtime")) === "host");
}
// syncPfReplyable shows "Allow replies by default" only for a claude binary:
// replies are claude-only on the server, and a default nothing honours is a
// setting that lies.
function syncPfReplyable() {
  // Replies off (server kill-switch, /api/meta) or a non-claude bin: the row is
  // hidden, and the save line below (see replyableToSend) keeps the stored value
  // rather than dropping it.
  $("pf-replyable-row").hidden = globalThis.repliesEnabled !== true || !isClaudeBinName($("pf-bin").value);
}
// --- the GH block of the profile editor (N1) --------------------------------
// ghApps: the instance's GH App names from /api/meta (names only; the client id
// and key path never reach the browser). Loaded once at boot by initEnv.
let ghApps = [];
// stEntries: the instance's static_tokens as /api/meta describes them (names,
// env names, hosts; never a value or where it is read from). Loaded at boot.
let stEntries = [];
// awscEntries: the instance's aws_connections as /api/meta describes them (name,
// label, account, region, whether it can write; never the source profile).
let awscEntries = [];
// secretSources: the secret sources the daemon has configured, from /api/meta's secret_sources, in config order:
// [{type: "store" | "file" | "env", path?}] (path only for a file; no values, no names). [] when none are configured, and null
// until applyCredLists has read a /api/meta answer: the profile page says nothing about sources while it does not know them.
// They are read once at daemon start, so the meta load that fills the lists is the only time they are read.
let secretSources = null;
// applyCredLists takes the credential lists out of a /api/meta answer and repaints
// the profile form's pickers. The ticks the operator has made in an open form are
// kept; only a tick on an entry that was defined a moment ago and is gone now is
// dropped (ticksAfterRefresh). A repaint is skipped when nothing changed, so a
// refresh never disturbs a form that needs none.
function applyCredLists(meta) {
  const apps = meta && Array.isArray(meta.github_apps) ? meta.github_apps : [];
  const sts = meta && Array.isArray(meta.static_tokens) ? meta.static_tokens : [];
  const awscs = meta && Array.isArray(meta.aws_connections) ? meta.aws_connections : [];
  const srcs = meta && Array.isArray(meta.secret_sources) ? meta.secret_sources : [];
  const names = (l) => l.map((e) => (typeof e === "string" ? e : e.name));
  const oldSt = names(stEntries), oldAwsc = names(awscEntries);
  const changed = JSON.stringify([ghApps, stEntries, awscEntries, secretSources]) !== JSON.stringify([apps, sts, awscs, srcs]);
  ghApps = apps;
  stEntries = sts;
  awscEntries = awscs;
  secretSources = srcs;
  if (!changed && credListsPainted) return;
  credListsPainted = true;
  renderStPicker(ticksAfterRefresh(readStTicked(), oldSt, names(sts)));
  renderAwscPicker(ticksAfterRefresh(readAwscTicked(), oldAwsc, names(awscs)));
  renderGhOwners(readGhRows()); // a row on a removed App or token keeps it, shown, for the server to name
  syncEditorActions();
  // The profile page reads the same lists: a row it called missing may exist now.
  if (typeof pfvMetaChanged === "function") pfvMetaChanged();
}
let credListsPainted = false;
// refreshCredLists re-reads /api/meta and repaints the pickers: when the
// Profiles tab is shown and after a Credentials change. Newest answer wins; a
// failed fetch leaves the lists as they were. `view` is a GET /api/credentials
// answer the caller has just read (loadCredentials); without one the line's
// view is fetched.
let credListsSeq = 0;
async function refreshCredLists(view) {
  refreshPfCreds(view);
  const seq = ++credListsSeq;
  let meta;
  try { meta = await api("/api/meta"); } catch (_) { return; }
  if (seq !== credListsSeq) return;
  applyCredLists(meta);
}

// --- the profile form's CLAUDE.md imports row -------------------------------
// pfImportsSet: what GET /api/bundle/imports said when the form was last
// filled (the files a box would get, and what was left out), or null before the
// first answer and after a failure (pfImportsFailed tells the two apart).
// pfImportsAbsent: the route answered 404, which is how the server says "no box
// layer or the bundle is off". The row is then hidden, not shown as an error:
// there is nothing to give and nothing the user did wrong. The stored
// imports_off still rides along on Save (importsOffToSend).
let pfImportsSet = null;
let pfImportsFailed = false;
let pfImportsAbsent = false;
let pfImportsSeq = 0;
async function refreshPfImports() {
  const seq = ++pfImportsSeq;
  // Bundling is off: the route is not registered, so asking is a guaranteed 404
  // (#151). That is the "absent" answer already; take it without the request.
  // Before /api/meta has answered nothing is known, so the request still goes.
  if (metaLoaded && !bundleImports) {
    pfImportsSet = null;
    pfImportsFailed = false;
    pfImportsAbsent = true;
    paintPfImports();
    return;
  }
  let set = null;
  let failed = false;
  let absent = false;
  try {
    const v = await api("/api/bundle/imports", { signal: deadlineSignal(5000) });
    if (v && typeof v === "object" && Array.isArray(v.files)) set = v;
    else failed = true;
  } catch (e) {
    if (e && e.status === 404) absent = true;
    else failed = true;
  }
  if (seq !== pfImportsSeq) return;
  pfImportsSet = set;
  pfImportsFailed = failed;
  pfImportsAbsent = absent;
  paintPfImports();
}
// paintPfImports applies importsRowState to the row. The checkbox is the source
// of truth for the switch (fillForm sets it from the stored imports_off), so
// this never writes its checked state. Run from syncEditorActions (after its
// lock loop, which re-enables every checkbox) and on a tier, account or switch
// change, so the row and the profile it describes cannot disagree.
function paintPfImports() {
  const row = $("pf-imports-row");
  if (!row) return;
  const view = profiles.find((x) => x.name === selectedProfileName()) || null;
  const tier = (metaLoaded && !boxRuntime) || pfImportsAbsent || segValue($("pf-runtime")) === "host" ? "host" : "box";
  const st = importsRowState({
    tier,
    account: $("pf-account").value,
    accounts: accountsCache,
    set: pfImportsSet,
    failed: pfImportsFailed,
    off: !$("pf-imports").checked,
  });
  row.hidden = st.hidden;
  const cb = $("pf-imports");
  const locked = editorState(view).locked;
  cb.disabled = st.disabled || locked;
  cb.classList.toggle("off", cb.disabled);
  $("pf-imports-list").textContent = st.list;
  $("pf-imports-warn").textContent = st.warn;
  $("pf-imports-warn").hidden = !st.warn;
  $("pf-imports-refused").textContent = st.refused;
  $("pf-imports-refused").hidden = !st.refused;
}

// --- the desktop profile page's reach view (profilepage.js) -----------------
// pfCredsView: what GET /api/credentials said when the Profiles tab was last
// shown (the store lock and the elevate windows), or null: never fetched, or
// it failed, and the reach words then have no Store part and no window. Desktop
// only, like the New session box that reads the same view (spawnpanel.js).
let pfCredsView = null;
let pfCredsSeq = 0;
// `known` is a view the caller has just read: it is used as it is, with no second
// request, and still wins over a fetch that is in flight.
async function refreshPfCreds(known) {
  if (!drawerDesktop()) return;
  const seq = ++pfCredsSeq;
  let got = null;
  if (known && typeof known === "object") {
    got = known;
  } else {
    try {
      const v = await api("/api/credentials", { signal: deadlineSignal(5000) });
      if (v && typeof v === "object") got = v;
    } catch (_) { /* no creds answer: no Store part, no window */ }
  }
  if (seq !== pfCredsSeq) return;
  pfCredsView = got;
  if (typeof pfvMetaChanged === "function") pfvMetaChanged();
}

// The stored binding as loaded: the editor has no field for its extra egress
// hosts, so they are carried unchanged on save (see ghBindingFromForm).
let pfLoadedGh = null;
// What apps of the project may also read on GitHub (the binding's app_permissions) is carried the same way. Remove takes it away with the next
// Save (pfGhAppsOff); without an owner there is nothing of it to keep, so the line goes with the last one.
let pfGhAppsOff = false;
function paintPfGhApps() {
  const text = appsGitHubAlso(pfLoadedGh && pfLoadedGh.app_permissions);
  $("pf-gh-apps").hidden = text === "" || readGhRows().length === 0;
  $("pf-gh-apps-t").textContent = text;
  $("pf-gh-apps").classList.toggle("gone", pfGhAppsOff);
  $("pf-gh-apps-rm").textContent = pfGhAppsOff ? "Undo" : "Remove";
  $("pf-gh-apps-rm").setAttribute("aria-label", (pfGhAppsOff ? "Undo removing: " : "Remove: ") + text);
}
function pfGhAppsToggle() {
  pfGhAppsOff = !pfGhAppsOff;
  paintPfGhApps();
}
let ghRowSeq = 0;
function ghField(cls, labelText, ctrl) {
  const col = document.createElement("div");
  col.className = "fcol " + cls;
  const id = "pf-gh-f" + (++ghRowSeq);
  ctrl.id = id;
  const lab = document.createElement("label");
  lab.className = "flab";
  lab.htmlFor = id;
  lab.textContent = labelText;
  col.append(lab, ctrl);
  return col;
}
// renderGhOwners paints one row per owner: App or token picker, owner login, repos, and a
// remove button. Rows are rebuilt from plain {owner, app, token, repos} objects, so
// add and remove never lose what was typed in the other rows (readGhRows first).
function renderGhOwners(rows) {
  const host = $("pf-gh-owners");
  host.replaceChildren();
  rows.forEach((r, i) => {
    const row = document.createElement("div");
    row.className = "frow pf-gh-owner";
    const sel = document.createElement("select");
    sel.className = "fld pf-gh-app";
    // A stored App that is no longer defined stays selectable, so opening and
    // saving a profile never silently re-points it; the server then names it.
    // One picker for both kinds of owner: an App (values app:<name>) or a
    // personal access token entry (token:<entry>); see readGhRows.
    const apps = ghApps.includes(r.app) || !r.app ? ghApps : [...ghApps, r.app];
    const pats = ghUsableTokens(stEntries).map((e) => e.name);
    if (r.token && !pats.includes(r.token)) pats.push(r.token);
    if (!apps.length && !pats.length) {
      const o = document.createElement("option");
      o.value = ""; o.textContent = "no App or token defined"; o.disabled = true;
      sel.append(o);
    }
    for (const [label, kind, list] of [["Apps", "app", apps], ["Personal access tokens", "token", pats]]) {
      if (!list.length) continue;
      const grp = document.createElement("optgroup");
      grp.label = label;
      for (const n of list) {
        const o = document.createElement("option");
        o.value = kind + ":" + n; o.textContent = n;
        grp.append(o);
      }
      sel.append(grp);
    }
    sel.value = r.token ? "token:" + r.token : r.app ? "app:" + r.app : apps.length ? "app:" + apps[0] : pats.length ? "token:" + pats[0] : "";
    const note = document.createElement("p");
    note.className = "tiny pf-gh-pat-note";
    note.textContent = "A personal access token is not narrowed by CuliBox: the permissions above do not apply to it and it may reach more than these repositories. CuliBox only checks that each request names one of them. It is long-lived and is not revoked when the session ends.";
    note.hidden = !sel.value.startsWith("token:");
    sel.addEventListener("change", () => { note.hidden = !sel.value.startsWith("token:"); });
    const owner = document.createElement("input");
    owner.type = "text"; owner.className = "fld pf-gh-owner-name"; owner.placeholder = "culiops";
    owner.autocomplete = "off"; owner.spellcheck = false; owner.value = r.owner || "";
    const repos = document.createElement("textarea");
    repos.className = "fld pf-gh-repos"; repos.rows = 2; repos.spellcheck = false;
    repos.placeholder = "one per line or comma separated"; repos.value = r.repos || "";
    const rm = document.createElement("button");
    rm.type = "button"; rm.className = "btn pf-gh-rm"; rm.textContent = "×";
    rm.setAttribute("aria-label", "Remove owner " + (i + 1));
    rm.addEventListener("click", () => {
      const cur = readGhRows();
      cur.splice(i, 1);
      renderGhOwners(cur);
      syncEditorActions();
    });
    const rmCol = document.createElement("div");
    rmCol.className = "fcol rm";
    rmCol.append(rm);
    row.append(ghField("app", "App or token", sel), ghField("own", "Owner", owner), ghField("repos", "Repositories", repos), rmCol, note);
    host.append(row);
  });
  $("pf-gh-noapps").hidden = ghApps.length > 0 || ghUsableTokens(stEntries).length > 0;
}
function readGhRows() {
  return [...$("pf-gh-owners").querySelectorAll(".pf-gh-owner")].map((row) => {
    const pick = row.querySelector(".pf-gh-app").value;
    return {
      owner: row.querySelector(".pf-gh-owner-name").value,
      app: pick.startsWith("app:") ? pick.slice(4) : "",
      token: pick.startsWith("token:") ? pick.slice(6) : "",
      repos: row.querySelector(".pf-gh-repos").value,
    };
  });
}
// renderGhPerms draws one row per permission: a checkbox (ticked = read) and, for
// the keys the server lets be written, a read | write seg that shows only while
// the row is ticked. levels = ghPermLevels' shape.
function renderGhPerms(levels) {
  const host = $("pf-gh-perms");
  host.replaceChildren();
  for (const k of GH_PERMS) {
    const lev = levels[k] || "off";
    const row = document.createElement("div");
    row.className = "pf-gh-perm";
    const lab = document.createElement("label");
    lab.className = "pf-check";
    const cb = document.createElement("input");
    cb.type = "checkbox"; cb.dataset.perm = k; cb.checked = lev !== "off";
    lab.append(cb, document.createTextNode(k.replace(/_/g, " ")));
    row.append(lab);
    let seg = null;
    if (GH_WRITABLE.includes(k)) {
      seg = document.createElement("div");
      seg.className = "seg pf-gh-level";
      seg.dataset.permLevel = k;
      seg.setAttribute("role", "group");
      seg.setAttribute("aria-label", k.replace(/_/g, " ") + " level");
      buildSeg(seg, [{ value: "read", label: "read" }, { value: "write", label: "write" }], lev === "write" ? "write" : "read", () => syncGhWriteWarn());
      seg.hidden = !cb.checked;
      row.append(seg);
    }
    cb.addEventListener("change", () => {
      $("pf-gh-perm-err").hidden = true;
      if (seg) { seg.hidden = !cb.checked; if (!cb.checked) setSegValue(seg, "read"); }
      syncGhWriteWarn();
    });
    host.append(row);
  }
  syncGhWriteWarn();
}
function readGhPerms() {
  const out = {};
  for (const cb of $("pf-gh-perms").querySelectorAll("input[data-perm]")) {
    const seg = $("pf-gh-perms").querySelector('.pf-gh-level[data-perm-level="' + cb.dataset.perm + '"]');
    out[cb.dataset.perm] = !cb.checked ? "off" : seg && segValue(seg) === "write" ? "write" : "read";
  }
  return out;
}
// syncGhWriteWarn shows the one-line write warning under the permissions. The
// wording depends on the work mode (a copy can push, a folder profile cannot),
// so syncPfMode calls it too.
function syncGhWriteWarn() {
  const el = $("pf-gh-write-warn");
  if (!el) return;
  const text = ghWriteWarning(readGhPerms(), pfMode() !== "copy");
  el.textContent = text;
  el.hidden = !text;
}
$("pf-gh-apps-rm").addEventListener("click", pfGhAppsToggle);
$("pf-gh-add").addEventListener("click", () => {
  renderGhOwners([...readGhRows(), { owner: "", app: "", token: "", repos: "" }]);
  syncEditorActions();
  const last = $("pf-gh-owners").querySelector(".pf-gh-owner:last-child .pf-gh-owner-name");
  if (last) last.focus();
});

// --- the Tokens block of the profile editor (N3) ---------------------------
// renderStPicker draws one checkbox per entry, plus one for each ticked name the
// instance no longer defines (shown as "(not defined)"), so a save never drops
// a stored name silently: the server refuses it by name instead.
function renderStPicker(ticked) {
  const host = $("pf-st-list");
  host.replaceChildren();
  const defined = new Set(stEntries.map((e) => e.name));
  const groups = stGroups(stEntries);
  const missing = (ticked || []).filter((n) => !defined.has(n)).sort();
  if (missing.length) groups.push({ provider: "not defined", entries: missing.map((name) => ({ name, missing: true })) });
  for (const g of groups) {
    const head = document.createElement("span");
    head.className = "tiny mut pf-st-group";
    head.textContent = g.provider;
    host.append(head);
    for (const e of g.entries) {
      const lab = document.createElement("label");
      lab.className = "pf-check pf-st-entry";
      const cb = document.createElement("input");
      cb.type = "checkbox"; cb.dataset.token = e.name; cb.checked = (ticked || []).includes(e.name);
      cb.addEventListener("change", () => { $("pf-st-err").hidden = true; });
      const text = document.createElement("span");
      text.className = "pf-st-text";
      const nm = document.createElement("span");
      nm.textContent = e.missing ? e.name + " (not defined)" : e.label ? e.label + " · " + e.name : e.name;
      text.append(nm);
      if (e.prod) {
        // The AWS production chip, so a production token reads as one.
        const chip = document.createElement("span");
        chip.className = "bdg aws prod";
        chip.textContent = "production";
        text.append(" ", chip);
      }
      for (const line of e.missing ? [] : [e.description, stEntryLine(e)]) {
        if (!line) continue;
        const d = document.createElement("span");
        d.className = "tiny mut pf-st-line";
        d.textContent = line;
        text.append(d);
      }
      lab.append(cb, text);
      host.append(lab);
    }
  }
  $("pf-st-none").hidden = groups.length > 0;
}
function readStTicked() {
  return [...$("pf-st-list").querySelectorAll("input[data-token]")].filter((cb) => cb.checked).map((cb) => cb.dataset.token);
}

// --- the Library block of the profile editor (design 2026-12-10 section 5) -----------------------------------
// One tick per library entry, MCP servers, Skills, Plugins, Program folders, then Tools, the entries pfv-library.js's loader holds (shared: one GET /api/library, cached).
// pfLibPicks is the project's library as the form holds it, [{kind, name, tokens?}]: readForm sends it, so a pick whose row is not drawn
// (the list is still loading, the block is off, the library no longer lists the entry) and a saved token choice are kept; a tick adds a pick
// with no tokens (a choice is made, never guessed), an untick takes the pick and its tokens away.
// Under a ticked MCP entry with two or more candidate tokens (or a saved token that is no longer one) is a tick per token, 44px each, indented
// (#448): the rows, which ticks are on and what a tick saves are librarymodel.js's (libTokenGroup, libTokenNext), the same the project page draws.
// Under a ticked MCP entry or plugin the words libProblems gives for it (libPhoneProblemText, no links) follow the form: syncLibBlock re-reads them.
// Under a ticked folder, the project page's own line (pfv-library.js pflFolderLine), no link. Under a ticked tool, the line of its state
// (libProblems), no action.
// While the form's tier is Host (#485) only skills load: the risk line is above the list (syncPfLibHost), every other group is headed
// "box sessions only", its ticks can't be newly taken, and one that is on stays on, with nothing under it.
let pfLibPicks = [];
let pfLibHad = new Set(); // names of the MCP picks that had tokens saved when the editor was filled (libTokenNext's hadChoice)
let pfLibRows = []; // [{entry | null, kind, name, cb, text, lines, toks, tokKey, tokRows}] of the rows drawn
let pfLibHeads = []; // [{el, kind, title}] of the group labels drawn
let pfLibStored = []; // the picks the form was filled with: on Host one of these can be ticked again, with its tokens
let pfLibSeq = 0;
let pfLibLoading = false;
function renderLibPicker(p) {
  const picks = [];
  for (const q of Array.isArray(p && p.library) ? p.library : []) {
    if (!q || typeof q !== "object" || !LIB_PICK_KINDS.includes(q.kind) || typeof q.name !== "string" || q.name === "") continue;
    if (picks.some((x) => x.kind === q.kind && x.name === q.name)) continue;
    const pick = { kind: q.kind, name: q.name };
    // The names in the order they are saved, each once (as profileview.js pfvLibPicks reads them); none left is no key.
    const names = q.kind === "mcp" && Array.isArray(q.tokens) ? q.tokens.filter((n, i) => typeof n === "string" && n !== "" && q.tokens.indexOf(n) === i) : [];
    if (names.length) pick.tokens = names;
    picks.push(pick);
  }
  pfLibPicks = picks;
  pfLibStored = picks.map((q) => Object.assign({}, q));
  pfLibHad = new Set(picks.filter((q) => q.tokens).map((q) => q.name));
  const seq = ++pfLibSeq;
  // The first draw asks (pflLoad: cached once there is a list); the answer redraws the rows from the picks the form holds by then. A tool's
  // state changes by itself (an install), so a project with one, or with a server that runs from one, asks again.
  const waits = (q) => q.kind === "tool" || (q.kind === "mcp" && typeof pflEntries === "function" &&
    pflEntries().some((e) => e && e.kind === "mcp" && e.name === q.name && e.source && e.source.type === "tool"));
  const ask = typeof pflLoad === "function" ? pflLoad(picks.some(waits)) : null;
  pfLibLoading = !!ask;
  if (ask) ask.then(() => { if (seq === pfLibSeq) { pfLibLoading = false; drawLibPicker(); } }, () => {});
  drawLibPicker();
}
function drawLibPicker() {
  const host = $("pf-lib-list");
  host.replaceChildren();
  pfLibRows = [];
  pfLibHeads = [];
  if (typeof pflEntries !== "function") return; // no library loader on this page
  const entries = pflEntries().filter((e) => e && typeof e === "object" && typeof e.name === "string");
  // Only while the list is being asked for, or after a failed ask, is there nothing to draw but a line (the picks stay in pfLibPicks).
  // A list that loaded empty still draws the saved picks, each "Not in the library.".
  const fail = !entries.length && typeof pflErr === "string" && pflErr !== "" ? PFL_LOAD_FAIL(pflErr) : "";
  if (!entries.length && (pfLibLoading || fail)) {
    const d = document.createElement("span");
    d.className = "tiny mut pf-st-line";
    d.textContent = pfLibLoading ? PFL_LOADING : fail; // a retry in flight is "Loading", not the failure it follows
    host.append(d);
    return;
  }
  for (const [kind, title] of [["mcp", PFL_MCP_GROUP], ["skill", PFL_SKILL_GROUP], ["plugin", PFL_PLUGIN_GROUP], ["folder", LIBF_KIND], ["tool", LIBT_KIND]]) {
    // Every box's own entries (playwright) are always on: no tick.
    const list = entries.filter((e) => e.kind === kind && e.every_box !== true);
    const gone = pfLibPicks.filter((q) => q.kind === kind && !entries.some((e) => e.kind === kind && e.name === q.name));
    if (!list.length && !gone.length) continue;
    const head = document.createElement("span");
    head.className = "tiny mut pf-st-group";
    head.textContent = title;
    pfLibHeads.push({ el: head, kind, title });
    host.append(head);
    // A tool row's chip is the Library table's state chip, not words for a tick: its state is the line syncLibBlock draws.
    const chips = new Map(libRowsFor(list, kind).map((r) => [r.name, typeof r.chip === "string" ? r.chip : ""]));
    for (const e of list) {
      const r = { entry: e, kind, name: e.name };
      host.append(drawLibRow(r, chips.get(e.name) || ""));
      if (r.toks) host.append(r.toks);
    }
    // A pick the library lacks is never dropped here (the list may be stale): drawn ticked, with PFL_NOT_IN_LIBRARY; the user unticks it.
    for (const q of gone) host.append(drawLibRow({ entry: null, kind, name: q.name }, "", PFL_NOT_IN_LIBRARY));
  }
  syncLibBlock();
  if (typeof pflWatch === "function") pflWatch(); // a tool that installs: its line goes when it is ready
}
// libPhoneRefresh: a newer list landed (pfv-library.js pflLanded). The rows and their ticks stay; their words follow.
function libPhoneRefresh() {
  if (!pfLibRows.length) return;
  for (const r of pfLibRows) if (r.entry) r.entry = pflEntries().find((e) => e && e.kind === r.kind && e.name === r.name) || r.entry;
  syncLibBlock();
}
function drawLibRow(r, chip, fixed) {
  const lab = document.createElement("label");
  lab.className = "pf-check";
  const cb = document.createElement("input");
  cb.type = "checkbox";
  cb.checked = pfLibPicks.some((q) => q.kind === r.kind && q.name === r.name);
  cb.addEventListener("change", () => {
    pfLibPicks = pfLibPicks.filter((q) => !(q.kind === r.kind && q.name === r.name));
    const was = r.kind !== "skill" && segValue($("pf-runtime")) === "host" ? pfLibStored.find((q) => q.kind === r.kind && q.name === r.name) : null;
    if (cb.checked) pfLibPicks.push(was ? Object.assign({}, was) : { kind: r.kind, name: r.name });
    syncLibBlock();
  });
  const text = document.createElement("span");
  text.className = "pf-st-text";
  const nm = document.createElement("span");
  nm.textContent = r.name;
  text.append(nm);
  if (chip) {
    const c = document.createElement("span");
    c.className = "chip chip-needs lib-chip";
    c.textContent = chip;
    text.append(c);
  }
  lab.append(cb, text);
  // An MCP entry the library lists has a place for its token ticks under it, filled by syncLibBlock (empty while there is nothing to choose).
  let toks = null;
  if (r.entry && r.kind === "mcp") {
    toks = document.createElement("div");
    toks.className = "pf-lib-toks";
    toks.setAttribute("role", "group");
    toks.setAttribute("aria-label", LIB_TOKEN_LABEL + " for " + r.name);
  }
  pfLibRows.push(Object.assign(r, { cb, text, lines: [], fixed: fixed || "", toks, tokKey: null, tokRows: [] }));
  // A Mac: whether the box VM can read the folder comes later; syncLibBlock then says so under a ticked one.
  if (r.entry && r.kind === "folder" && r.entry.programs >= 0 && typeof vmrpCheck === "function") {
    vmrpCheck(r.entry.path).then((vm) => {
      if (!vm || !pfLibRows.includes(r)) return;
      r.vm = vm.state;
      syncLibBlock();
    });
  }
  return lab;
}
// pfLibBase: the project as the form stands now, as libProblems and libTokenGroup read it (its draft, less the entry's own tokens_chosen).
function pfLibBase() {
  const view = profiles.find((x) => x.name === selectedProfileName()) || null;
  const inline = awsInlineToSend(pfInlineAws, pfAwsRemoved);
  return {
    tokens: readStTicked(), aws_connections: readAwscTicked(), aws_inline: inline || null,
    github_owners: readGhRows().map((o) => o.owner).filter(Boolean),
    egress_allow: $("pf-net-block").hidden ? [] : egressAllowFromText($("pf-egress-allow").value),
    binding_hosts: view && Array.isArray(view.binding_hosts) ? view.binding_hosts : [],
  };
}
// drawLibTokens: the ticks under one entry (g: libTokenGroup's, or null for none). The rows are drawn again only when the list of tokens or of
// stale names changed; else the ticks are updated in place, so the one just pressed keeps its focus. A tick that cannot change (a bearer
// entry's last, or an unticked box once LIB_MAX_TOKENS are ticked) is disabled, with its reason in words (a title would not show on a touch
// screen); a locked project's are all disabled.
function drawLibTokens(r, g, off) {
  if (!r.toks) return;
  const key = g ? g.rows.join("\n") + "\u0000" + g.stale.map((q) => q.token + ":" + q.text).join("\n") : "";
  if (key !== r.tokKey) {
    r.tokKey = key;
    r.tokRows = [];
    r.toks.replaceChildren();
    if (g) {
      // The label the project page draws (pfv-library.js pflTokenTicks), at the top of the group.
      const head = document.createElement("span");
      head.className = "tiny mut pf-st-line";
      head.textContent = LIB_TOKEN_LABEL;
      r.toks.append(head);
      const prod = new Set((Array.isArray(stEntries) ? stEntries : []).filter((t) => t && t.prod === true).map((t) => t.name));
      for (const n of g.rows) {
        const lab = document.createElement("label");
        lab.className = "pf-check pf-lib-tok";
        const cb = document.createElement("input");
        cb.type = "checkbox";
        // A press toggles `checked`, then fires `click`, which bubbles to .ped, where syncPfMode runs syncLibBlock and sets every tick from the saved
        // pick: that would put this one back before its `change` came. So the press is folded into the pick on `click` (this listener runs before
        // the bubble reaches .ped); `change` (a keyboard or assistive press that sends only that) runs it again, and it gives the same answer.
        const take = () => {
          const pick = pfLibPicks.find((q) => q.kind === r.kind && q.name === r.name);
          const cur = pick ? libTokenGroup(r.entry, Object.assign({}, pfLibBase(), { tokens_chosen: pick.tokens || [] }), stEntries) : null;
          if (!cur) return;
          const next = libTokenNext(r.entry, cur, n, cb.checked, pfLibHad.has(r.name));
          if (next) pick.tokens = next;
          else delete pick.tokens;
          syncLibBlock();
        };
        cb.addEventListener("click", take);
        cb.addEventListener("change", take);
        const text = document.createElement("span");
        text.className = "pf-st-text";
        const nm = document.createElement("span");
        nm.textContent = n;
        text.append(nm);
        if (prod.has(n)) {
          const c = document.createElement("span");
          c.className = "chip chip-prod lib-chip";
          c.textContent = "PROD";
          text.append(c);
        }
        const stale = g.stale.find((q) => q.token === n);
        if (stale) {
          const line = document.createElement("span");
          line.className = "tiny pf-st-line lib-need";
          line.textContent = stale.text;
          text.append(line);
        }
        lab.append(cb, text);
        r.toks.append(lab);
        r.tokRows.push({ name: n, cb, text, why: null });
      }
    }
  }
  if (!g) return;
  for (const t of r.tokRows) {
    t.cb.checked = g.on.includes(t.name);
    // A bearer entry's last tick, or an unticked box once LIB_MAX_TOKENS are ticked (librarymodel.js libTokenOff).
    const why = libTokenOff(g, t.name);
    t.cb.disabled = off || why !== "";
    t.cb.classList.toggle("off", off);
    if (why && !t.why) {
      t.why = document.createElement("span");
      t.why.className = "tiny mut pf-st-line lib-why";
      t.text.append(t.why);
    } else if (!why && t.why) {
      t.why.remove();
      t.why = null;
    }
    if (t.why) t.why.textContent = why;
  }
}
// syncPfLibHost: while the form's tier is Host, the project page's risk line (profileview.js PFV_LIB_HOST_RISK) above the ticks.
function syncPfLibHost() {
  const el = $("pf-lib-host");
  el.hidden = segValue($("pf-runtime")) !== "host";
  el.textContent = el.hidden ? "" : PFV_LIB_HOST_RISK;
}
// syncLibBlock: display only, safe on every input event (syncPfMode): the block is off for a locked template, like Tokens and
// Websites; on Host the entries that are not skills can't be newly ticked (#485). Each ticked
// MCP row shows what stops it from loading as the form stands now, and its token ticks (drawLibTokens).
function syncLibBlock() {
  syncPfLibHost();
  const onHost = !$("pf-lib-host").hidden;
  for (const h of pfLibHeads) h.el.textContent = onHost && h.kind !== "skill" ? PFL_GROUP_BOX_ONLY(h.title) : h.title;
  const view = profiles.find((x) => x.name === selectedProfileName()) || null;
  const off = editorState(view).locked;
  const base = pfLibBase();
  for (const r of pfLibRows) {
    const pick = pfLibPicks.find((q) => q.kind === r.kind && q.name === r.name);
    const boxOnly = onHost && r.kind !== "skill";
    const closed = off || (boxOnly && !pick && !pfLibStored.some((q) => q.kind === r.kind && q.name === r.name));
    r.cb.classList.toggle("off", closed);
    r.cb.disabled = closed;
    let want = [];
    const muted = new Set(); // the lines that wait for something on their own (an install)
    const words = (probs) => probs.map((q) => {
      const text = libPhoneProblemText(q);
      if (q.muted) muted.add(text);
      return text;
    }).filter((t) => t !== "");
    let group = null;
    if (pick && r.fixed) want = [r.fixed];
    else if (boxOnly) want = [];
    else if (pick && r.entry && (r.entry.kind === "mcp" || r.entry.kind === "plugin")) {
      // A plugin has only the Websites line of each remote server's host (libProblems), in the same words, and no token ticks.
      const draft = Object.assign({ tokens_chosen: pick.tokens || [] }, base);
      // A stale token's line sits by its own tick; the rest are the entry's line.
      const probs = libProblems(r.entry, draft, stEntries, pflEntries()).filter((q) => q.code !== "token_stale" && !(q.code === "token_kind" && q.token));
      // An MCP entry has one such line of its own at most, and one for its tool; a plugin has one per host of its remote servers.
      want = words(probs);
      group = libTokenGroup(r.entry, draft, stEntries);
    } else if (pick && r.entry && r.entry.kind === "folder") {
      const line = pflFolderLine(r.entry, r.vm);
      want = line ? [line] : [];
    } else if (pick && r.entry && r.entry.kind === "tool") {
      want = words(libProblems(r.entry, {}, []));
    }
    drawLibTokens(r, group, off);
    // One span per line (.pf-st-line is a block): an entry has one at most, a plugin one per host of its remote servers. Updated in place.
    while (r.lines.length > want.length) r.lines.pop().remove();
    want.forEach((text, i) => {
      if (!r.lines[i]) {
        const line = document.createElement("span");
        line.className = "tiny pf-st-line lib-need";
        r.lines.push(line);
        r.text.append(line);
      }
      if (r.lines[i].textContent !== text) r.lines[i].textContent = text;
      r.lines[i].classList.toggle("lib-busy", muted.has(text));
    });
  }
}

// --- the AWS connections block of the profile editor (#155) ---------------
// renderAwscPicker draws one checkbox per connection, plus one for each ticked
// name the instance no longer defines (shown as "(not defined)"), so a save
// never drops a stored name silently: the server refuses it by name instead.
function renderAwscPicker(ticked) {
  const host = $("pf-awsc-list");
  host.replaceChildren();
  const rows = awscPickerRows(awscEntries, ticked);
  for (const r of rows) {
    const lab = document.createElement("label");
    lab.className = "pf-check pf-st-entry";
    const cb = document.createElement("input");
    cb.type = "checkbox"; cb.dataset.awsc = r.name; cb.checked = (ticked || []).includes(r.name);
    cb.addEventListener("change", () => { $("pf-awsc-err").hidden = true; syncEditorActions(); });
    const text = document.createElement("span");
    text.className = "pf-st-text";
    const nm = document.createElement("span");
    nm.textContent = r.missing ? r.name + " (not defined)" : r.label ? r.label + " · " + r.name : r.name;
    text.append(nm);
    if (r.prod) {
      const chip = document.createElement("span");
      chip.className = "bdg aws prod";
      chip.textContent = "production";
      text.append(" ", chip);
    }
    if (r.write) {
      const chip = document.createElement("span");
      chip.className = "bdg aws write";
      chip.textContent = "write";
      text.append(" ", chip);
    }
    const entry = awscEntries.find((e) => e.name === r.name);
    for (const line of r.missing ? [] : [entry && entry.description, r.account && "account " + r.account + (entry && entry.region ? " · " + entry.region : "")]) {
      if (!line) continue;
      const d = document.createElement("span");
      d.className = "tiny mut pf-st-line";
      d.textContent = line;
      text.append(d);
    }
    lab.append(cb, text);
    host.append(lab);
  }
  $("pf-awsc-none").hidden = rows.length > 0;
}
function readAwscTicked() {
  return [...$("pf-awsc-list").querySelectorAll("input[data-awsc]")].filter((cb) => cb.checked).map((cb) => cb.dataset.awsc);
}

// --- The inline AWS binding of a legacy profile (N2) -----------------------
// Not editable: a summary, "Convert to a connection" (POST
// /api/profiles/{name}/convert-aws) and "Remove". The profile runs unchanged
// until one of the two is used. Every string below that came from the server
// goes in through textContent.
let pfAwsBusy = false;
// paintPfAws draws the block from pfInlineAws / pfAwsRemoved / pfAwsDone.
function paintPfAws() {
  const has = !!pfInlineAws;
  const removed = has && pfAwsRemoved;
  $("pf-aws-block").hidden = !has && !pfAwsDone;
  $("pf-aws-sum").hidden = !has || removed;
  $("pf-aws-removed").hidden = !removed;
  $("pf-aws-done").textContent = pfAwsDone;
  $("pf-aws-done").hidden = !pfAwsDone;
  $("pf-aws-sum-text").textContent = has ? inlineAWSSummary(pfInlineAws) : "";
  closePfAwsConfirm();
}
function closePfAwsConfirm() {
  $("pf-aws-confirm").hidden = true;
  $("pf-aws-ack").hidden = true;
  $("pf-aws-ack-cb").checked = false;
  $("pf-aws-convert-err").hidden = true;
  $("pf-aws-convert-err").textContent = "";
}
// syncPfAwsAck: with the write warning showing, Convert waits for "I understand".
function syncPfAwsAck() {
  if (!$("pf-aws-ack").hidden && !$("pf-aws-ack-cb").checked) {
    $("pf-aws-confirm-go").disabled = true;
    $("pf-aws-confirm-go").classList.add("off");
  }
}
function openPfAwsConfirm() {
  if (!pfInlineAws || !selectedProfileName()) return;
  closePfAwsConfirm();
  $("pf-aws-confirm-text").textContent = convertAWSConfirm(selectedProfileName()) + " Unsaved changes to this project are discarded.";
  $("pf-aws-confirm").hidden = false;
  syncEditorActions();
  $("pf-aws-confirm-go").focus();
}
async function convertPfAws(ackWrite) {
  const name = selectedProfileName();
  if (!name || pfAwsBusy) return;
  const err = $("pf-aws-convert-err");
  err.hidden = true;
  pfAwsBusy = true;
  syncEditorActions();
  let res = null;
  try {
    res = await api("/api/profiles/" + encodeURIComponent(name) + "/convert-aws", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(ackWrite ? { ack_write: true } : {}),
    });
  } catch (e) {
    pfAwsBusy = false;
    if (e.status === 409 && e.code === "needs_ack") {
      // The role the profile uses can write to the account: D4 wording, then
      // "I understand", then the same request again with ack_write.
      const v = (e.body && e.body.verdict) || {};
      $("pf-aws-ack-text").textContent = CRED_D4 + " " + CRED_D4_REMEDY;
      $("pf-aws-ack-actions").textContent = Array.isArray(v.actions) && v.actions.length ? "Allowed here: " + v.actions.join(", ") : "";
      $("pf-aws-ack-cb").checked = false;
      $("pf-aws-ack").hidden = false;
    } else if (e.code === "profile_changed") {
      // The stored profile moved under the convert: show what it holds now, with
      // the sentence in the block's status line (the reload clears the error line).
      await reloadPfAfterConvert(name, convertAWSErrText(e));
      return;
    } else {
      err.textContent = convertAWSErrText(e) || awsErrText(e);
      err.hidden = false;
    }
    syncEditorActions();
    return;
  }
  pfAwsBusy = false;
  await reloadPfAfterConvert(name, "Converted to the connection " + String(res && res.connection) + ". The project now uses it; the next session gets a new box.");
}
// reloadPfAfterConvert shows what the server now holds (the convert changed the
// stored profile), then the result line.
async function reloadPfAfterConvert(name, done) {
  try {
    await loadProfiles(false);
    // The convert created a connection: the pickers must list it before fillForm
    // ticks it, or it shows as "(not defined)" until the next refresh.
    await refreshCredLists();
    fillForm(await api("/api/profiles/" + encodeURIComponent(name)));
    pfAwsDone = done;
    paintPfAws();
    renderProfileList();
  } catch (e) { setDialogError("settings-modal", "Converted, but reloading the project failed: " + e.message); }
  syncEditorActions();
}
$("pf-aws-convert").addEventListener("click", openPfAwsConfirm);
$("pf-aws-confirm-cancel").addEventListener("click", () => { closePfAwsConfirm(); syncEditorActions(); $("pf-aws-convert").focus(); });
$("pf-aws-confirm-go").addEventListener("click", () => convertPfAws(!$("pf-aws-ack").hidden && $("pf-aws-ack-cb").checked));
$("pf-aws-ack-cb").addEventListener("change", syncEditorActions);
$("pf-aws-remove").addEventListener("click", () => { pfAwsRemoved = true; paintPfAws(); syncEditorActions(); $("pf-aws-undo").focus(); });
$("pf-aws-undo").addEventListener("click", () => { pfAwsRemoved = false; paintPfAws(); syncEditorActions(); $("pf-aws-remove").focus(); });
// The Keyboard shortcuts buttons in Appearance and About open the help screen.
// (#bug-open is wired in bugreport.js; these two belong to the shortcuts feature.)
$("kbd-open-settings").onclick = () => showShortcuts();
$("kbd-open-about").onclick = () => showShortcuts();
// The "none defined" hints and the picker's pointer open the Credentials tab on
// the group they are about.
for (const a of document.querySelectorAll("#settings-modal a[data-creds-group]")) {
  a.addEventListener("click", (ev) => { ev.preventDefault(); openSettings("creds", a.dataset.credsGroup); });
}

// The allowlist's live rows, as the editor sees them: envRows(cfg) turns a
// saved profile into rows, the table renders and edits them in place, and
// rowsToConfig turns them back into the two fields the server stores.
let pfEnvRows = [];
// The stored profile's own runtime string ("" when it names none), kept for
// runtimeToSend's fallback.
let pfStoredRuntime = "";
// The stored profile as loaded (GET /api/profiles/{name}, the full config). The
// work-mode fields (clone_of, default_cwd, clone_share) are read back from their
// own inputs on save (wmFieldsToSend), so this only keeps the values a hidden
// row cannot speak for: replyable (replyableToSend) and imports_off
// (importsOffToSend) are written back as stored when their row is not usable.
let pfLoaded = null;
// pfFormSnapshot: what readForm() gave for the form as fillForm last filled it (null when it could not be read). pfFormIsDirty compares the
// form with it, so any change counts, whatever made it (typing, a pick, a row's ×, AWS Remove), not only the ones that fire an event.
let pfFormSnapshot = null;
// The work mode and copy directory the loaded profile was saved with, for the
// "switching never deletes the copy" note (wmSwitchNote). Set by fillForm.
let pfSavedMode = "folder";
let pfSavedCopyDir = "";
// The stored profile's inline AWS binding exactly as loaded (null when it has
// none), and whether Remove was pressed since. readForm sends the binding back
// unchanged unless it was removed (awsInlineToSend).
let pfInlineAws = null;
let pfAwsRemoved = false;
// The repo whose merge warning (#370) the user confirmed in this form ("" for none): a save carries ack_merge_home only
// while the folder still is that repo (wmMergeAcked). Forgotten on every load.
let pfMergeAckRepo = "";
// The line shown after a convert, until the form is next filled.
let pfAwsDone = "";
function fillForm(p) {
  // Any load is the editor showing what it was given: a stale-save banner about
  // the form it replaces no longer applies.
  $("pf-stale").hidden = true;
  $("pf-name").value = p.name || "";
  $("pf-bin").value = p.bin || "";
  $("pf-base").value = p.base || "inherit";
  pfStoredRuntime = p.runtime || "";
  pfLoaded = p;
  // A new load asks its own keep-websites question (paintPfKeep): the answer for the form it replaces does not carry over.
  pfKeep = null;
  // The note a save left (saveProfile: it moved the project to Box) is about the form it replaces.
  pfMovedNote("");
  // A profile naming no tier runs on the instance default; /api/profiles has
  // already resolved it, so the seg lights the tier it really runs on. With Host off for the project (pfHostLock) it lights Box,
  // where New session opens it, and a save writes that (the project page's rule).
  const row = profiles.find((x) => x.name === p.name) || {};
  renderPfRuntime(pfHostLock(row).length ? "box" : segFromRuntime(p.runtime, row.runtime));
  renderPfAccount(p.account || "");
  $("pf-args").value = (p.args || []).join("\n");
  pfEnvRows = envRows(p);
  renderEnvRows($("pf-env-rows"), pfEnvRows, () => setDialogError("settings-modal", rowError(pfEnvRows)));
  // A private copy's workspace field is the folder it copies (clone_of), which
  // need not be one of the workspace options: the custom-path branch shows it.
  const copy = wmModeOf(p) === "copy";
  pfSavedMode = copy ? "copy" : "folder";
  pfSavedCopyDir = copy ? p.default_cwd || "" : "";
  for (const r of document.querySelectorAll('input[name="pf-mode"]')) r.checked = r.value === pfSavedMode;
  renderPfWorkspaceOptions(copy ? p.clone_of : p.default_cwd || "");
  $("pf-copy-dir").value = pfSavedCopyDir;
  $("pf-copy-share").value = contextPathsToText(p.clone_share);
  $("pf-clone-autoreturn").checked = !p.clone_no_auto_return;
  pfMergeAckRepo = "";
  paintPfMerge(!p.clone_no_auto_return, p.clone_merge_home === true);
  renderPfNotHome(p.name);
  $("pf-copy-warn").hidden = true;
  $("pf-copy-err").hidden = true;
  renderPfOptions(p.options || {});
  $("pf-context").value = contextPathsToText(p.context_paths);
  pfContextVMSync(false, true);
  $("pf-context-warn").hidden = true;
  $("pf-egress-allow").value = egressAllowToText(p.egress_allow);
  $("pf-egress-open").checked = !!p.egress_open;
  $("pf-egress-open-warn").hidden = !p.egress_open;
  $("pf-replyable").checked = !!p.replyable;
  // Checked = the box gets the files the CLAUDE.md imports; imports_off absent means on.
  $("pf-imports").checked = !p.imports_off;
  // The inline AWS binding is not editable here: it is carried as loaded and
  // shown as a summary (paintPfAws) until it is converted or removed.
  pfInlineAws = p.aws && typeof p.aws === "object" ? p.aws : null;
  pfAwsRemoved = false;
  pfAwsDone = "";
  paintPfAws();
  const gh = p.github || null;
  pfLoadedGh = gh;
  pfGhAppsOff = false;
  renderGhOwners(((gh && gh.owners) || []).map((o) => ({ owner: o.owner, app: o.app, token: o.token, repos: (o.repos || []).join("\n") })));
  renderGhPerms(ghPermLevels(gh));
  renderStPicker(Array.isArray(p.tokens) ? p.tokens : []);
  $("pf-st-err").hidden = true;
  renderAwscPicker(Array.isArray(p.aws_connections) ? p.aws_connections : []);
  $("pf-awsc-err").hidden = true;
  renderLibPicker(p);
  syncPfReplyable();
  syncEditorActions();
  refreshPfImports();
  pfFormSnapshot = pfFormSig(); // last: the form shows what it was given
}
// pfFormSig: the form as readForm reads it, as text; null when it cannot be read (an incomplete form).
function pfFormSig() {
  try { return JSON.stringify(readForm()); } catch (e) { return null; }
}
// pfFormIsDirty: the editor holds something nobody saved. An unsaved new or duplicated project (no saved name) always does; a saved project
// does when the form no longer reads as it did when it was filled, or cannot be read at all.
function pfFormIsDirty() {
  if (selectedProfile === "") return true;
  const now = pfFormSig();
  return now === null || now !== pfFormSnapshot;
}
// syncEditorActions is the single place that decides what the editor may do,
// so a dimmed button and the reason it is dimmed can never disagree. .off is
// only the look; the real disabled attribute is what actually closes a
// control, and without it a dimmed button still takes a click and a
// keystroke.
const PF_LOCK_TEXT = "Built-in template — read only. Duplicate it to make one you own.";
function syncEditorActions() {
  const view = profiles.find((p) => p.name === selectedProfileName()) || null;
  const st = editorState(view);
  $("pf-lock").hidden = !st.locked;
  $("pf-lock").textContent = PF_LOCK_TEXT; // Desk's sentence (pfDeskLock) is put back on the next profile
  $("pf-delete").textContent = dkProfileRemove(view).label;
  for (const [id, state] of [["pf-save", st.save], ["pf-delete", st.delete], ["pf-duplicate", st.duplicate]]) {
    const b = $(id);
    b.classList.toggle("off", state === "off");
    b.disabled = state === "off";
  }
  // A read-only built-in profile can't Save, so Duplicate — the one action
  // that actually does something — takes the primary look instead; an
  // editable profile keeps Save as the primary and Duplicate plain.
  $("pf-save").classList.toggle("pri", !st.locked);
  $("pf-duplicate").classList.toggle("pri", st.locked);
  // Every interactive control the editor pane holds: a locked profile's fields
  // (.fld), its containment/option .seg buttons, its bare bool checkboxes (no
  // class of their own), and the allowlist's row buttons and "+ add" triggers
  // (.btn) — a read-only profile that still lets a row be added or removed is
  // the exact thing #pf-lock's caption is promising will not happen.
  for (const f of $("manage").querySelectorAll(".ped .fld, .ped .seg button, .ped .btn, .ped input[type=checkbox], .ped input[type=radio]")) {
    f.classList.toggle("off", st.locked);
    f.disabled = st.locked;
  }
  // After the loop above, which re-enables every unlocked checkbox: the merge switch also needs automatic return (#370).
  paintPfMerge($("pf-clone-autoreturn").checked, $("pf-clone-merge").checked, st.locked);
  // After the loop above, which re-enables every unlocked field.
  const nm = $("pf-name");
  nm.classList.toggle("off", st.nameLocked);
  nm.disabled = st.nameLocked;
  nm.title = st.nameLocked ? "A saved project's name is fixed. Duplicate it to use another name." : "";
  // After the lock loop above, which re-enabled every seg button: Host is off where New session opens the project on Box anyway.
  syncPfHostLock();
  // After the lock loop above, which re-enabled the imports checkbox too.
  paintPfImports();
  // After the lock loop above, which re-enabled every .fld: the credential blocks close on the lock only. A Host project is offered
  // them and keeps what it is given (readForm, pfKeepsOnHost).
  const aws = awsFieldsState(st.locked);
  // A profile binds AWS inline or by named connections, never both: an inline
  // binding closes the picker until it is converted or removed (awscExclusiveState).
  // The picker closes on the lock only, like the other credential blocks: a Host project is offered it too.
  const inline = awsInlineToSend(pfInlineAws, pfAwsRemoved);
  const excl = awscExclusiveState(readAwscTicked().length, inline ? inline.role_arn : "");
  for (const id of ["pf-aws-convert", "pf-aws-remove", "pf-aws-undo", "pf-aws-confirm-go", "pf-aws-confirm-cancel"]) {
    const b = $(id);
    b.classList.toggle("off", aws.disabled || pfAwsBusy);
    b.disabled = aws.disabled || pfAwsBusy;
  }
  // Both set (a stored profile the server would refuse): the connections win the
  // display, so converting is closed and untick/remove is the way out.
  if (excl.inlineDisabled) {
    $("pf-aws-convert").classList.add("off");
    $("pf-aws-convert").disabled = true;
  }
  $("pf-aws-sum-note").textContent = excl.inlineDisabled ? excl.note : "Read only. This project still runs unchanged until you convert it.";
  for (const f of $("pf-awsc-block").querySelectorAll(".fld, input[type=checkbox]")) {
    f.classList.toggle("off", aws.disabled || excl.pickerDisabled);
    f.disabled = aws.disabled || excl.pickerDisabled;
  }
  // The whole row, label text included, not only its checkbox.
  for (const row of $("pf-awsc-list").querySelectorAll(".pf-st-entry")) {
    row.classList.toggle("off", aws.disabled || excl.pickerDisabled);
  }
  $("pf-awsc-note").textContent = excl.pickerDisabled ? excl.note : "";
  $("pf-awsc-note").hidden = !excl.pickerDisabled || aws.disabled;
  syncPfAwsAck();
  // The GH block closes on exactly the same terms (the lock).
  for (const f of $("pf-gh-block").querySelectorAll(".fld, .btn, input[type=checkbox], .seg button")) {
    f.classList.toggle("off", aws.disabled);
    f.disabled = aws.disabled;
  }
  paintPfGhApps();
  // And so does the Tokens block.
  for (const f of $("pf-st-block").querySelectorAll(".fld, .btn, input[type=checkbox]")) {
    f.classList.toggle("off", aws.disabled);
    f.disabled = aws.disabled;
  }
  // The Network block (websites, open access) is on for a Host project too, but a save that adds a website moves the project to Box
  // (readForm, pfAutoBox; #414 D2). Locked like the rest.
  for (const f of $("pf-net-block").querySelectorAll(".fld, input[type=checkbox]")) {
    f.classList.toggle("off", aws.disabled);
    f.disabled = aws.disabled;
  }
  // Last but one: the lock loop above re-enabled every radio, and this is the pass that
  // knows the tier, the instance and the lock together. (On Host it also closes the Library entries that are not skills: syncLibBlock.)
  syncPfMode();
  // Last: the keep-websites question decides whether Save is on screen (its two buttons are the save while it lists websites).
  paintPfKeep();
}
// pfMode: the work mode the editor shows. A disabled radio that is checked still
// matches :checked, so a copy profile on a host seg or a copy-less instance
// reads as "copy" and keeps its fields on save.
function pfMode() {
  const r = document.querySelector('input[name="pf-mode"]:checked');
  return r && r.value === "copy" ? "copy" : "folder";
}
// syncPfMode: display only, safe on every input event. It never touches the
// network and never reads layout, and it never un-checks a radio: a copy that
// cannot run here is still a copy, it only says why.
function syncPfMode() {
  const mode = pfMode();
  const view = profiles.find((p) => p.name === selectedProfileName()) || null;
  const st = wmCardState({ runtime: segValue($("pf-runtime")), mode, unavailable: cloneUnavailable, locked: editorState(view).locked });
  $("pf-cwd-lab").textContent = mode === "copy" ? "Folder to copy" : "Default workspace";
  syncGhWriteWarn();
  $("pf-copy-block").hidden = mode !== "copy";
  const folderRadio = document.querySelector('input[name="pf-mode"][value="folder"]');
  const copyRadio = document.querySelector('input[name="pf-mode"][value="copy"]');
  copyRadio.disabled = st.copyDisabled;
  copyRadio.classList.toggle("off", st.copyDisabled);
  $("pf-mode-copy-card").classList.toggle("off", st.copyDisabled);
  folderRadio.closest(".pf-mode-card").classList.toggle("off", folderRadio.disabled);
  $("pf-mode-copy-why").textContent = st.copyReason;
  // No box layer means every session is host, whatever the seg shows.
  const folderCopy = wmFolderCopy((metaLoaded && !boxRuntime) || segValue($("pf-runtime")) === "host");
  $("pf-mode-folder-body").textContent = folderCopy.body;
  $("pf-mode-diff-commit").textContent = folderCopy.commitCell;
  $("pf-mode-diff-home").textContent = folderCopy.homeCell;
  $("pf-mode-hint").textContent = st.hint;
  $("pf-mode-hint").hidden = !st.hint;
  const note = wmSwitchNote(pfSavedMode, mode, pfSavedCopyDir, window.HOME_DIR || "");
  $("pf-mode-switch").textContent = note;
  $("pf-mode-switch").hidden = !note;
  const ghBinding = ghBindingFromForm({ owners: readGhRows(), permissions: readGhPerms() });
  $("pf-copy-gh").hidden = st.copyDisabled || !wmNeedsGitHubHint(mode, ghBinding, readStTicked(), stEntries);
  pfDeskLock(view); // after the radios above: Desk's work mode stays fixed
  syncLibBlock(); // after syncEditorActions' lock loop re-enabled every checkbox: on Host only the Library's skills can be newly ticked
}
// pfDeskLock: the built-in Desk (#397) is editable but for the fields it fixes: their controls are disabled and #pf-lock says so.
// Last in every pass that re-enables controls (syncEditorActions, syncPfMode).
function pfDeskLock(view) {
  const lk = dkLockModel(view);
  if (!lk) return;
  const bar = $("pf-lock");
  bar.textContent = lk.note;
  bar.hidden = false;
  dkPhoneLock($, view);
}
// paintPfMerge: the merge checkbox from the auto-return box and the switch (wmMergeSwitch): off and disabled without automatic
// return, the box and its label dimmed (.pf-off) with the reason as the title.
function paintPfMerge(autoReturn, mergeHome, locked) {
  const st = wmMergeSwitch(autoReturn, mergeHome, locked);
  const cb = $("pf-clone-merge"), lab = $("pf-clone-merge-lab");
  cb.checked = st.checked;
  cb.disabled = st.disabled;
  lab.title = st.title;
  lab.classList.toggle("pf-off", st.disabled);
}
// renderPfNotHome: what the last return left behind for this profile, from the
// profile list's view (the editor's own GET has no such state). Per branch the
// reason, the fix and, when the server has one, the specific guard or git error.
// Every string is box-derived or server text: textContent only.
function renderPfNotHome(name) {
  const host = $("pf-nothome");
  const view = profiles.find((x) => x.name === name);
  const nh = view && view.not_home;
  const rows = [];
  for (const b of (nh && Array.isArray(nh.branches) ? nh.branches : [])) {
    const row = document.createElement("div");
    row.className = "pf-nh-row";
    const why = document.createElement("span");
    why.className = "pf-nh-why";
    why.textContent = notHomeReasonText(b);
    row.appendChild(why);
    if (notHomeDetail(b)) {
      const d = document.createElement("span");
      d.className = "pf-nh-detail";
      d.textContent = notHomeDetail(b);
      row.appendChild(d);
    }
    const fixText = notHomeFix(name, nh.base, b);
    if (fixText) {
      const fix = document.createElement("span");
      fix.className = "pf-nh-fix mut";
      fix.textContent = fixText;
      row.appendChild(fix);
    }
    // not-ff and an overridable refusal: the row's own button asks first, then runs the return with this one override (#426).
    const overLabel = notHomeOverrideLabel(b);
    if (overLabel) {
      const own = document.createElement("button");
      own.type = "button";
      own.className = "btn btn-sm pf-nh-own";
      own.textContent = overLabel;
      own.onclick = () => cameHomeOverride(name, b, own);
      row.appendChild(own);
    }
    rows.push(row);
  }
  // This block is the project's home for work not home on the phone and in the modal (#424): the one action sits here, the same
  // fast-forward-only return the project page's button starts. Drawn when a plain return can bring some branch.
  if (nh && notHomeBring(nh.branches)) {
    const row = document.createElement("div");
    row.className = "pf-nh-row pf-nh-bring";
    const go = document.createElement("button");
    go.type = "button";
    go.className = "btn btn-sm pf-nh-act";
    go.textContent = "Bring work home now";
    go.onclick = () => cameHomeBringHome(name, go);
    row.appendChild(go);
    rows.push(row);
  }
  if (!rows.length && nh && nh.error) {
    const row = document.createElement("div");
    row.className = "pf-nh-row";
    row.textContent = notHomeLabel(nh) + ": " + nh.error;
    rows.push(row);
  }
  // The merge switch (#370), built after the error check above (a row of its own would hide "could not be read"): its line when on, and the last merge or why it was refused (toasts can be missed). textContent only.
  const mergeNote = mergeHomeLine(view && view.merge_home);
  if (mergeNote) {
    const last = nh && nh.merge;
    const when = (at) => { const d = new Date(at); return Number.isNaN(d.getTime()) ? String(at || "") : d.toLocaleString(); };
    const lastText = mergeLastLine(last, when);
    const row = document.createElement("div");
    row.className = "pf-nh-row pf-nh-merge" + (mergeRefused(last) ? " pf-nh-refused" : "");
    const why = document.createElement("span");
    why.className = "pf-nh-why";
    why.textContent = mergeNote;
    row.appendChild(why);
    if (lastText) {
      const d = document.createElement("span");
      d.className = "pf-nh-detail";
      d.append(...pathBreakNodes(lastText, document));
      row.appendChild(d);
    }
    // A refusal whose reason has a panel (files flagged for review, files host tools run by themselves) opens it (#424).
    const home = mergeHomeTarget(last, name, view);
    if (home) row.appendChild(safetyHomeLink("Review", home.state, home.ctx, { cls: "pf-nh-home", title: "Open the files this refusal names" }));
    rows.unshift(row);
  }
  // Files in the copy that no commit has: they do not come home, so the editor says so beside the branches.
  const uncText = uncommittedLabel(nh && nh.uncommitted, nh && nh.uncommitted_cut);
  if (uncText) {
    const row = document.createElement("div");
    row.className = "pf-nh-row";
    row.textContent = uncText;
    rows.push(row);
  }
  // Files flagged for review (#346): the count opens the review of this profile's records, at every width (#424).
  const flText = handbackCountText(view && view.flagged);
  if (flText) {
    const row = document.createElement("div");
    row.className = "pf-nh-row";
    const open = document.createElement("button");
    open.type = "button";
    open.className = "btn gh pf-flagged";
    open.textContent = flText;
    open.onclick = () => openHandback(handbackProfileSel(view));
    row.appendChild(open);
    rows.push(row);
  }
  host.replaceChildren(...rows);
  host.hidden = rows.length === 0;
}
// pfFillCopyDir: a copy with no directory yet gets ~/box-clones/<folder name>,
// never a directory another profile already writes. Only fills an empty field.
function pfFillCopyDir() {
  if (pfMode() !== "copy" || $("pf-copy-dir").value.trim()) return;
  const me = selectedProfileName();
  const taken = profiles.filter((x) => x.name !== me).map((x) => x.default_cwd).filter(Boolean);
  const dir = wmCopyDirSuggestion(pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value), window.HOME_DIR || "", taken);
  if (dir) $("pf-copy-dir").value = dir;
}
// The editor lives in a closed <dialog> at boot, where focus() is a silent
// no-op; only grab focus when the dialog is actually on screen.
function newProfile() {
  selectedProfile = "";
  // bin starts as a real value, not just the placeholder: a blank bin hides the
  // claude-only options (Model, Effort) while the field still reads "claude" (#35).
  fillForm({ base: "inherit", bin: "claude" });
  setDialogError("settings-modal", "");
  renderProfileList();
  syncEditorActions();
  if ($("settings-modal").open) $("pf-name").focus();
}
function readForm() {
  const p = { name: $("pf-name").value.trim(), bin: $("pf-bin").value.trim(), base: $("pf-base").value };
  // The inline binding is not edited here: it goes back as loaded unless Remove was pressed.
  const aws = awsInlineToSend(pfInlineAws, pfAwsRemoved);
  if (aws) p.aws = aws;
  const gh = ghBindingFromForm({
    owners: readGhRows(), permissions: readGhPerms(), egress_allow: pfLoadedGh && pfLoadedGh.egress_allow,
    app_permissions: pfGhAppsOff ? null : pfLoadedGh && pfLoadedGh.app_permissions,
  });
  if (gh) p.github = gh;
  const tokens = stTokensToSend(readStTicked());
  if (tokens) p.tokens = tokens;
  // Every pick the user did not untick, each with the tokens chosen for it. Sorted: the order a tick was made in is not a change
  // (pfFormIsDirty reads this text).
  if (pfLibPicks.length) p.library = pfvSortPicks(pfLibPicks.map((q) => (q.tokens ? Object.assign({}, q, { tokens: q.tokens.slice() }) : Object.assign({}, q))));
  // Only when a connection is ticked: no key keeps a legacy profile's JSON as it was.
  const conns = awscToSend(readAwscTicked());
  if (conns) p.aws_connections = conns;
  const acct = $("pf-account").value;
  if (acct && acct !== ACCT_DEFAULT) p.account = acct;
  const args = $("pf-args").value.split("\n").map((s) => s.trim()).filter(Boolean);
  if (args.length) p.args = args;
  const { env, secrets } = rowsToConfig(pfEnvRows);
  if (Object.keys(env).length) p.env = env;
  if (secrets.length) p.secrets = secrets;
  const opts = {};
  for (const ctrl of $("pf-options").querySelectorAll("[data-optkey]")) {
    if (ctrl.dataset.opttype === "bool") opts[ctrl.dataset.optkey] = ctrl.checked;
    // A <=4-choice enum renders as a .seg (see renderPfOptions): its value
    // lives in data-value on the container, not in a form control's .value.
    else if (ctrl.classList.contains("seg")) {
      const v = segValue(ctrl);
      if (v) opts[ctrl.dataset.optkey] = v;
    } else if (ctrl.dataset.custom === "1") {
      // The typed id as it stands, valid or not: the server refuses one that does not fit, in words, rather than the save dropping it.
      const v = optCustomText(ctrl);
      if (v) opts[ctrl.dataset.optkey] = v;
    } else if (ctrl.value) opts[ctrl.dataset.optkey] = ctrl.value;
  }
  if (Object.keys(opts).length) p.options = opts;
  // default_cwd, and for a private copy clone_of and clone_share too, come from
  // the work-mode fields only: a copy saved without edits keeps all three.
  Object.assign(p, wmFieldsToSend(pfMode(), {
    folder: pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value),
    copyDir: $("pf-copy-dir").value,
    shareText: $("pf-copy-share").value,
    autoReturn: $("pf-clone-autoreturn").checked,
    // The merge switch (#370). Its ack rides only when the warning was confirmed for this very folder; a stored switch whose
    // folder changed is asked again by the server (400 merge_home_ack, which cdSendProfile turns into the warning).
    mergeHome: $("pf-clone-merge").checked,
    mergeAck: wmMergeAcked($("pf-clone-merge").checked, pfMergeAckRepo, pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value)),
  }));
  const ctx = contextPathsFromText($("pf-context").value);
  if (ctx.length) p.context_paths = ctx;
  Object.assign(p, egressToSend(!$("pf-net-block").hidden, $("pf-egress-allow").value, $("pf-egress-open").checked));
  if (replyableToSend(!$("pf-replyable-row").hidden, $("pf-replyable").checked, pfLoaded && pfLoaded.replyable)) p.replyable = true;
  // A row the user cannot use (host tier, no box layer, an account without personal
  // config, a locked profile) keeps the stored value rather than dropping it.
  const importsUsable = !$("pf-imports-row").hidden && !$("pf-imports").disabled;
  if (importsOffToSend(importsUsable, $("pf-imports").checked, pfLoaded && pfLoaded.imports_off)) p.imports_off = true;
  // The phone has no Box only control (Settings > Profiles sets it): a stored lock is kept,
  // never added or cleared here. Without this the whole-profile PUT would drop it silently.
  if (pfLoaded && pfLoaded.box_only === true) p.box_only = true;
  // The tier is always sent as shown (see runtimeToSend): a blank would let the
  // instance default decide, and on a host-default instance that turns a profile
  // the editor lit as "box" into a host one. It is read last, from the whole profile:
  // with no box layer, whether a blank is kept depends on whether p holds a token,
  // egress, a readable folder or a private copy, and those keys are set above.
  const rt = runtimeToSend(segValue($("pf-runtime")), pfStoredRuntime, !metaLoaded || !!boxRuntime, p);
  if (rt) p.runtime = rt;
  // A Host or tier-less project that holds folders it can read, websites or a private copy is sent as Box in this same save (#414 D2,
  // profileform.js pfAutoBox), and so is one that holds credentials nobody chose Host for (pfKeepsOnHost): the server refuses those as
  // they are, and the phone's blocks are on for a Host project. The seg keeps the pick it shows (runtimeToSend); saveProfile says when
  // the save moved it.
  return pfAutoBox(p, pfKeepsOnHost(p.runtime)).doc;
}
// pfKeepsOnHost: the form's credentials may stay on Host when `tier` is sent (profileform.js pfHostKeeps): the project is stored as Host,
// or the user picked Host here, on a project stored as Box or on a draft. Every Host save asks (saveProfile), so that pick is answered
// before anything is written. A project that names no tier only reads Host, from the instance's default: nobody picked it.
function pfKeepsOnHost(tier) {
  return pfHostKeeps(tier, pfStoredRuntime, pfStoredRuntime === "box" || !selectedProfileName());
}
// --- the first credential keeps the websites (#414 D9, keephosts.js), as the project page's Access block asks it ----------------
// pfKeep: the question's state for the form on screen ({state: "loading" | "ready" | "failed", model, ticked}), null until the form's
// draft first takes the saved project from no binding to one. fillForm forgets it. pfKeepSig: what #pf-keep shows, so a pass that
// changes nothing does not rebuild the panel (its ticks and the focus stay).
let pfKeep = null;
let pfKeepSig = "";
// pfKeepAsk: the state when `draft` (readForm's) is the saved project's first binding and cuts its network (keepTrigger: not with open
// access to websites, nor for a draft that stays on Host), else null. The ask goes out the first time, once per load of the form:
// removing the binding and adding it again does not ask again (profilepage.js pfvKeepSync). A draft that is not saved yet (New, Duplicate) has no box history to ask about.
function pfKeepAsk(draft) {
  const name = selectedProfileName();
  if (!name || !pfLoaded || !keepTrigger(pfLoaded, draft)) return null;
  if (pfKeep) return pfKeep;
  const k = { state: "loading", model: null, ticked: null };
  pfKeep = k;
  keepFetch(name, draft).then((reply) => {
    k.model = keepModel(reply);
    k.ticked = keepTicked(k.model);
    k.state = "ready";
  }, () => { k.state = "failed"; }).then(() => {
    // The whole pass, not the panel alone: Save, off while the question was out, is the lock's again.
    if (pfKeep === k) syncEditorActions();
  });
  return k;
}
// paintPfKeep: the question in #pf-keep, under AWS connections, and Save following it: hidden while the question lists websites (its
// "Save with N websites" and "Save without them" are the save then), off while it is asked (bounded, keepFetch). With no box history
// it is the title and one line, and Save stays; a failed ask is one muted line, and Save stays. Save's caption follows what it writes
// (readForm): a Host project given a website is saved as Box and asks nothing (#414 D2), so it reads "Save", not "Save…". It also shows
// #pf-host-creds, the project page's line (pfv-cloud.js PFC_HOST_CREDS_LINE), while what it writes leaves a credential on Host. The last
// step of syncEditorActions, which has set Save's own state by then, and the per-edit pass (the .ped input and change listener).
function paintPfKeep() {
  const slot = $("pf-keep");
  if (!slot) return;
  const draft = readForm();
  $("pf-host-creds").hidden = draft.runtime !== "host" || pfCredsPhrase(draft) === "";
  // Not while a save is running: withPending owns the label then.
  if ($("pf-save").getAttribute("aria-busy") !== "true") $("pf-save").textContent = saveLabel(draft.runtime === "host" ? "host" : "box");
  const k = pfKeepAsk(draft);
  const shown = !!k && k.state === "ready" && k.model.state !== "skip";
  const sig = !k ? "" : shown ? "ready:" + k.model.state + ":" + k.model.rows.map((r) => r.host).join(",") : k.state;
  if (sig !== pfKeepSig) {
    const wasShown = pfKeepSig.startsWith("ready:"); // the question was on screen before this pass
    pfKeepSig = sig;
    const kids = [];
    if (k && k.state === "failed") {
      const note = document.createElement("p");
      note.className = "keep-note";
      note.textContent = KEEP_FAILED;
      kids.push(note);
    } else if (shown) {
      kids.push(keepPanel(k.model, { onSave: (hosts) => saveProfile(hosts), onWithout: () => saveProfile([]) }, k.ticked));
    }
    slot.replaceChildren(...kids);
    slot.hidden = kids.length === 0;
    // Each time the question comes on screen it is brought into view: on a phone a first credential in the GitHub or Tokens block hides
    // Save, and the question sits above, under AWS connections (measured off-screen at 390x800). "nearest" moves nothing when it is in
    // view; a pass that keeps it up does not scroll (F6).
    if (shown && !wasShown && typeof slot.scrollIntoView === "function") slot.scrollIntoView({ block: "nearest" });
  }
  const save = $("pf-save");
  save.hidden = shown && k.model.state === "list";
  if (k && k.state === "loading") {
    save.disabled = true;
    save.classList.add("off");
  }
}
// These three run while #settings-modal is open, so their errors go to the
// dialog's own inline line. A toast is fixed-position and paints beneath a modal
// backdrop, which would leave the failure invisible.
// pfSaveError: a Save that did not happen.
function pfSaveError(msg) {
  setDialogError("settings-modal", msg);
}
// pfMovedNote: the neutral line under the form after a save that moved the project to Box (pfMovedLine): a status note, not the
// error line, since the save worked (F11). "" hides it.
function pfMovedNote(text) {
  const el = $("pf-moved-note");
  if (!el) return;
  el.textContent = text;
  el.hidden = text === "";
  if (text && typeof el.scrollIntoView === "function") el.scrollIntoView({ block: "nearest" });
}
// saveProfile: the form's Save, and the keep-websites question's two buttons (keep: the websites ticked for "Save with N websites",
// [] for "Save without them"; a click on #pf-save passes its event, which is no answer).
async function saveProfile(keep) {
  const keepHosts = Array.isArray(keep) ? keep : null;
  // A typed model id that is empty or not an id holds Save (the reason is also under the field): never saved as "not set", never sent
  // for the server to refuse, and checked before the keep-websites question so a held Save raises nothing else.
  const idErr = optCustomBlock($("pf-options"));
  if (idErr) { pfSaveError(idErr); return; }
  // A question on screen is answered by its own buttons (Save is hidden then, and off while it is asked): the plain Save never goes
  // past it, so a first credential is never saved unasked.
  const k = keepHosts ? null : pfKeepAsk(readForm());
  if (k && (k.state === "loading" || (k.state === "ready" && k.model.state === "list"))) return;
  let p = readForm();
  // The save moves the project to Box (readForm, pfAutoBox): the line after it names what the user's own edit holds that could not stay
  // on Host, before the kept websites join it (the project page's rule).
  const moved = segValue($("pf-runtime")) === "host" && p.runtime === "box" ? pfMovedLine(pfBoxReasons(p, pfKeepsOnHost("host"))) : "";
  // The websites the question kept go into egress_allow in this same save.
  if (keepHosts && keepHosts.length) p = keepMerge(p, keepHosts);
  setDialogError("settings-modal", "");
  pfMovedNote("");
  $("pf-stale").hidden = true;
  if (!p.name || !p.bin) { pfSaveError("Name and Command are required."); return; }
  const rowsErr = rowError(pfEnvRows);
  if (rowsErr) { pfSaveError(rowsErr); return; }
  // No permission ticked: shown on the GH block itself as well as in the dialog's line.
  const ghErr = ghFormError({ owners: readGhRows(), permissions: readGhPerms() });
  $("pf-gh-perm-err").textContent = ghErr;
  $("pf-gh-perm-err").hidden = !ghErr;
  if (ghErr) { pfSaveError(ghErr); return; }
  // A copy with no folder or no directory must never go out: the server would
  // read it as a plain profile. Shown on the block as well as in the dialog's line.
  const wmErr = wmFormError(pfMode(), { folder: pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value), copyDir: $("pf-copy-dir").value });
  $("pf-copy-err").textContent = wmErr;
  $("pf-copy-err").hidden = !wmErr;
  if (wmErr) { pfSaveError(wmErr); return; }
  // From the editor's state, not the typed name: a saved profile's name is
  // read-only, and a draft (New, Duplicate) always creates, so Save cannot
  // leave a copy behind.
  const target = saveTarget(selectedProfile, p.name, profiles.map((x) => x.name));
  if (target.error) { pfSaveError(target.error); return; }
  // Containment is the one field whose consequence is worth naming before it is
  // written. box needs no question; host gives up the whole point of the box, and the question names the credentials that come along.
  // Asked about what the save writes: a Host pick that the save moves to Box (pfAutoBox) asks nothing.
  const ask = containmentConfirm(p.runtime === "host" ? "host" : "box", p.name, pfCredsPhrase(p));
  if (ask && !(await askConfirm(ask))) return;
  // From here the save is the slow part (PUT, refetch, fill), so the button
  // shows "Saving…" if it runs long and a second click is ignored. Validation
  // and the confirm above stay outside: they answer at once or by the user.
  // withPending restores only what is still its own, and fillForm re-syncs the
  // button mid-save, so re-run the form's own sync afterwards: its owner
  // (syncEditorActions: saveLabel text, off/disabled) has the last word.
  try {
    await withPending($("pf-save"), "Saving…", async () => {
      const editing = target.method === "PUT";
      const path = editing ? "/api/profiles/" + encodeURIComponent(target.name) : "/api/profiles";
      $("pf-st-err").hidden = true;
      $("pf-awsc-err").hidden = true;
      $("pf-context-warn").hidden = true;
      $("pf-copy-warn").hidden = true;
      $("pf-copy-err").hidden = true;
      let saved = null;
      const was = editing && pfLoaded ? pfLoaded.github : null;
      try {
        saved = await cdSendProfile(path, editing ? "PUT" : "POST", withSchema(editing ? withRev(p, pfLoaded) : p, pfSchema.get()));
      } catch (e) {
        // A save from a form the server has moved past keeps what the user typed
        // and offers Load latest; no other refusal is cured by a reload, so the
        // rest fall through to the lines below.
        const stale = staleSave(e);
        if (stale) { showPfStale(stale); return; }
        // A create refused because the name is taken means the list on screen
        // was behind: refresh it, so the editor's own check knows the name too.
        if (e.code === "profile_exists") await loadProfiles(false);
        // The per-block lines first, the dialog's line (which scrolls) last: they sit
        // above it, so un-hiding one after the scroll would push it back off screen.
        // A refusal that names a token entry is also shown on the Tokens block.
        if (/^tokens?\b/.test(e.message) || (p.tokens || []).some((n) => String(e.message).includes(n))) {
          $("pf-st-err").textContent = String(e.message);
          $("pf-st-err").hidden = false;
        }
        // Likewise a refusal that names aws_connections (an undefined name, too
        // many, or both bindings at once) shows on the connections block.
        if (/aws_connections/.test(e.message)) {
          $("pf-awsc-err").textContent = String(e.message);
          $("pf-awsc-err").hidden = false;
        }
        // A refusal about the private copy's fields, worded with the labels on screen.
        const ce = wmErrText(pfMode(), e.message);
        if (ce) {
          $("pf-copy-err").textContent = ce;
          $("pf-copy-err").hidden = false;
        }
        pfSaveError("Save failed: " + e.message);
        return;
      }
      // Show what the server now holds, not what was typed: the editor and the
      // stored profile can only disagree on screen if this step is skipped. The
      // write succeeded, so a failure here must not say "Save failed".
      // The profile now exists, so the editor is no longer a draft even if the
      // reload below fails (a second Save must PUT, not POST again).
      selectedProfile = p.name;
      // The save answered with the revision of what it stored: hold it, so a re-read that
      // fails below does not leave the old one (the next Save would be refused for this save).
      pfLoaded = withSavedRev(editing ? (pfLoaded || p) : p, saved);
      let reloadErr = "";
      try {
        // No background retry: one that succeeds later would leave the "Saved, but
        // reloading it failed" line on screen next to a good list.
        if (!(await loadProfiles(false))) throw new Error("the project list could not be refreshed");
        fillForm(await api("/api/profiles/" + encodeURIComponent(p.name)));
      } catch (e) { reloadErr = "Saved, but reloading it failed: " + e.message; }
      // The save moved the project to Box: the note under the form says why, after the refill that shows it (pfMovedLine); it is
      // no error, so not on the error line, which keeps only a failed reload. The same place says which apps now wait for a confirm.
      if (reloadErr) setDialogError("settings-modal", reloadErr);
      pfMovedNote([moved].concat(typeof pfappSaved === "function" ? pfappSaved(p.name, was, p.github) : []).filter(Boolean).join(" "));
      renderProfileList();
      // After fillForm, which clears the warning: the save is done, and what the box
      // may read is the user's call, so the warnings stay on the field (a toast would
      // paint beneath the modal) for as long as the editor is showing this profile.
      const warn = contextWarningsText(saved);
      $("pf-context-warn").textContent = warn;
      $("pf-context-warn").hidden = !warn;
      const shareWarn = wmShareWarningsText(saved);
      $("pf-copy-warn").textContent = shareWarn;
      $("pf-copy-warn").hidden = !shareWarn;
      // Un-hidden with no scroll it can sit under the Save bar. "nearest" moves
      // nothing when it is already on screen.
      if (shareWarn) $("pf-copy-warn").scrollIntoView({ block: "nearest" });
    });
  } finally {
    syncEditorActions();
  }
}
// The banner for a save the server refused as stale.
function showPfStale(model) {
  $("pf-stale-msg").textContent = model.message;
  $("pf-stale").hidden = false;
  $("pf-stale").scrollIntoView({ block: "nearest" });
}
// Load latest: drop the edits and show what the server holds now. The list is
// refetched first, so a profile deleted meanwhile is noticed and the editor goes
// back to a blank draft instead of failing to load it. A load that fails says so
// and leaves the banner and the form as they were (fillForm, which a successful
// load runs, is what hides the banner), so the old revision stays and the next
// Save is refused as stale again, which is the safe side.
async function reloadStaleProfile() {
  const name = selectedProfileName();
  setDialogError("settings-modal", "");
  if (!(await loadProfiles(false))) {
    setDialogError("settings-modal", "Load latest failed: the project list could not be refreshed. Your edits are still here.");
    return;
  }
  if (name && profiles.some((x) => x.name === name)) {
    if (!(await editProfile(name))) return; // editProfile said why
  } else newProfile();
}
// Duplicate is what makes a read-only built-in useful: a copy you own, seeded
// with what it does. It opens an UNSAVED draft, as New profile does, so Save
// creates exactly one profile under whatever name is typed. Writing the copy up
// front left it behind when the user renamed it and saved.
function duplicateProfile() {
  const name = selectedProfileName();
  if (!name) return;
  const draft = duplicateDraft(readForm(), name, profiles.map((x) => x.name));
  // Two profiles writing one clone directory would share a .git: a duplicate made
  // from copy mode never keeps the source's copy dir. Decided on the form's mode,
  // not on draft.clone_of: with the folder field cleared clone_of is omitted but
  // default_cwd (the source's clone dir) would still ride along.
  if (pfMode() === "copy") {
    const fresh = draft.clone_of ? wmCopyDirSuggestion(draft.clone_of, window.HOME_DIR || "", profiles.map((x) => x.default_cwd).filter(Boolean)) : "";
    if (fresh) draft.default_cwd = fresh;
    else delete draft.default_cwd;
  }
  selectedProfile = "";
  fillForm(draft);
  // fillForm took the saved mode and copy dir from an unsaved draft; nothing is
  // saved yet, so no "your private copy stays on disk" note may name a directory
  // that was never made.
  pfSavedMode = "folder";
  pfSavedCopyDir = "";
  syncPfMode();
  setDialogError("settings-modal", "");
  $("settings-modal").classList.add("editing");
  renderProfileList();
  syncEditorActions();
  $("pf-name").focus();
  $("pf-name").select();
}
// profilePageHolds: the desktop profile page holds unsaved block changes and is asking whether to leave them
// (profilepage.js pfvHold). true = the caller stops; `again` runs when the answer is Discard. Always false on a
// phone, where the page does not exist.
function profilePageHolds(again) {
  return typeof pfvHold === "function" && pfvHold(again);
}
async function editProfile(name) {
  setDialogError("settings-modal", "");
  selectedProfile = name;
  // Same drill-down as newProfile(); inert above 700px, where both columns
  // are already on screen.
  $("settings-modal").classList.add("editing");
  let loaded = true;
  try { fillForm(await api("/api/profiles/" + encodeURIComponent(name))); openSettings("manage"); }
  catch (e) { setDialogError("settings-modal", "Load failed: " + e.message); loaded = false; }
  renderProfileList();
  // The phone editor's Apps block (pfv-apps.js), read for this project.
  if (loaded && typeof pfappReload === "function") pfappReload(name);
  return loaded;
}
// pfPhoneAllowHost: the phone's "Open <project> with <host> filled in" (#409, as pfvAllowHost on the desktop page): the project's editor
// with <host> added as a new line of its websites box. Nothing is saved: the line sits in the box and the user's Save writes it.
// Answers "added", "present" (a line already holds the host: the box is left as it is) or "unavailable" (the editor did not load, or
// its websites box cannot be edited).
async function pfPhoneAllowHost(name, host) {
  host = typeof host === "string" ? host.trim() : "";
  if (!name || host === "") return "unavailable";
  closeDialog("spawn-modal");
  if (!(await editProfile(name))) return "unavailable";
  const box = $("pf-egress-allow");
  if (!box || box.disabled) return "unavailable";
  // The parser Save reads the box with (commas and newlines), so what Save would keep is what "present" means.
  const present = egressAllowFromText(box.value).includes(host);
  if (!present) {
    const base = String(box.value).replace(/\s+$/, "");
    box.value = base === "" ? host : base + "\n" + host;
    box.dispatchEvent(new Event("input", { bubbles: true }));
  }
  if (typeof box.scrollIntoView === "function") box.scrollIntoView({ block: "center" });
  box.focus();
  if (present) return "present";
  return "added";
}
// pfContextVMSync(edit): the lines under the readable paths box about paths the box VM cannot see (#428, vmfolders.js vmrpMount), one per
// path, drawn into #pf-context-vm. Only on a Mac. edit: the box was typed in, so the check waits for a pause; otherwise it runs at once.
// fresh: the editor is being shown (filled, or shown again), so what the VM saw before is not trusted: the cached answers are dropped.
function pfContextVMSync(edit, fresh) {
  const host = $("pf-context-vm"), box = $("pf-context");
  if (!host || !box || typeof vmrpMount !== "function") return;
  if (fresh === true && typeof vmrpForget === "function") vmrpForget();
  if (!host.vmrp) host.vmrp = vmrpMount(host);
  host.vmrp.set(contextPathsFromText(box.value), edit ? VMRP_DEBOUNCE_MS : 0);
}
// pfPhoneAddFolder: the phone's "Use in a project…" (#428, as pfvAddFolder on the desktop page): the project's editor with <path> added as
// a new line of its readable host paths. Nothing is saved: the line sits in the box and the user's Save writes it. Answers "added",
// "present" (a line already holds the path: the box is left as it is) or "unavailable" (the editor did not load, or its readable paths
// box cannot be edited). The project the editor already shows is not loaded again (that refills the form from the server and wipes what
// was typed): the line is added to the live box. Another project with unsaved edits open is "refused" (the edits stay); one with none is loaded.
async function pfPhoneAddFolder(name, path) {
  path = typeof path === "string" ? path.trim() : "";
  if (!name || path === "") return "unavailable";
  const editing = $("settings-modal").classList.contains("editing");
  if (editing && selectedProfile === name) {
    if (typeof openSettings === "function") openSettings("manage"); // the editor may be behind another Settings tab
  } else {
    if (editing && pfFormIsDirty()) return "refused";
    if (!(await editProfile(name))) return "unavailable";
  }
  const box = $("pf-context");
  if (!box || box.disabled) return "unavailable";
  // The parser Save reads the box with, so what Save would keep is what "present" means.
  const present = contextPathsFromText(box.value).includes(path);
  if (!present) {
    const base = String(box.value).replace(/\s+$/, "");
    box.value = base === "" ? path : base + "\n" + path;
    box.dispatchEvent(new Event("input", { bubbles: true }));
  }
  if (typeof box.scrollIntoView === "function") box.scrollIntoView({ block: "center" });
  box.focus();
  return present ? "present" : "added";
}
// pfPhoneOpenLibrary: the phone's "Choose tokens" (#448, as pfvOpenLibrary on the desktop page): the project's editor, scrolled to its Library block,
// where the token ticks are. Nothing is saved. Answers "opened", "refused" (another project's unsaved edits are open: they stay) or "unavailable"
// (the editor did not load). The project the editor already shows is not loaded again (that would refill the form from the server and wipe what was typed).
async function pfPhoneOpenLibrary(name) {
  if (!name) return "unavailable";
  const editing = $("settings-modal").classList.contains("editing");
  if (editing && selectedProfile === name) {
    if (typeof openSettings === "function") openSettings("manage"); // the editor may be behind another Settings tab
  } else {
    if (editing && pfFormIsDirty()) return "refused";
    if (!(await editProfile(name))) return "unavailable";
  }
  const block = $("pf-lib-block");
  if (!block) return "unavailable";
  if (typeof block.scrollIntoView === "function") block.scrollIntoView({ block: "start" });
  return "opened";
}
async function deleteProfile(name) {
  // Desk (#397) cannot be deleted: its button is Reset, which drops its stored changes and shows it again.
  const view = profiles.find((p) => p.name === name);
  if (view && dkProfileRemove(view).reset) {
    const said = await dkResetProfile(name, pfLoaded);
    if (said === null) return;
    setDialogError("settings-modal", said);
    if (!said) await editProfile(name);
    return;
  }
  // The sibling destructive action (kill session) has always confirmed; this one
  // used to delete on the first click.
  const ok = await deleteProfileAsk(name, await svGoesWith(view));
  if (!ok) return;
  setDialogError("settings-modal", "");
  let left;
  try { left = await api(deletePath(name, pfLoaded), { method: "DELETE" }); }
  catch (e) { setDialogError("settings-modal", "Delete failed: " + e.message); return; }
  if (left && left.warning) setDialogError("settings-modal", left.warning); // the project is gone, something of it is not
  await loadProfiles();
}
// The list shows every profile, built-ins included: a built-in is a thing you
// can read and duplicate, not a thing that should be invisible. `editable` is
// the server's own verdict (a profile is read-only precisely because it exists
// only as a code-level seed and has never been written to the store), so the
// marker is not inferred from the name.
let selectedProfile = "";
function selectedProfileName() { return selectedProfile; }
// Grouped as New session groups them (pfGroups, #414 spec §12): a "Projects" and a "Templates" heading (li.plist-grp), each over its
// rows; an empty group has no heading.
function renderProfileList() {
  const groups = pfGroups(profiles, window.HOME_DIR || "");
  const heading = (label) => {
    const li = document.createElement("li");
    li.className = "plist-grp";
    li.textContent = label;
    return li;
  };
  $("pf-list").replaceChildren(...[[PF_PROJECTS, groups.projects], [PF_TEMPLATES, groups.templates]].filter(([, list]) => list.length).flatMap(([label, list]) => [heading(label), ...list.map((p) => {
    const li = document.createElement("li");
    const b = document.createElement("button");
    b.type = "button";
    b.className = "pitem" + (p.name === selectedProfile ? " on" : "");
    const nm = document.createElement("span");
    nm.className = "pnm"; // never broken mid-word: app.css gives it a floor width and an ellipsis
    nm.textContent = p.name;
    b.appendChild(nm);
    // Where a read-only profile came from (built-in, config.json), by its `source`.
    const labels = profileListLabels(p);
    if (labels.badge) {
      const lk = document.createElement("span");
      lk.className = "lk";
      lk.textContent = labels.badge;
      b.appendChild(lk);
    }
    // Work that has not come home sits on the name's line, at every width.
    const nhLabel = notHomeLine(p.not_home);
    if (nhLabel) {
      const nh = document.createElement("span");
      nh.className = "pnothome";
      nh.textContent = nhLabel;
      nh.title = notHomeTitle(p.not_home);
      b.appendChild(nh);
    }
    // Files flagged for review (#346): a warning-tinted count on the name's line, the same words everywhere.
    const flText = handbackCountText(p.flagged);
    if (flText) {
      const fl = document.createElement("span");
      fl.className = "pflagged";
      fl.textContent = flText;
      fl.title = HANDBACK_TITLE;
      b.appendChild(fl);
    }
    b.onclick = () => editProfile(p.name);
    li.appendChild(b);
    return li;
  })]));
  // The desktop page lists the profiles in its nav instead (profilepage.js).
  if (typeof pfvRenderNav === "function") pfvRenderNav();
  // The Desk buttons name the one-click profile's folder and tier, and the setting lists every profile (#397).
  if (typeof dkPaint === "function") dkPaint();
}
$("pf-save").addEventListener("click", saveProfile);
$("pf-context").addEventListener("input", () => pfContextVMSync(true));
// newProfile() also runs once at boot (below) to seed the editor pane with a
// blank form before any profile is loaded — that call must NOT drill into the
// mobile editor view, so the class is added here, at the actual button press,
// rather than inside newProfile() itself.
$("pf-new").addEventListener("click", () => {
  if (profilePageHolds(() => $("pf-new").click())) return;
  // The desktop page has its own New profile page (pfv-new.js); the blank form below is the phone's.
  if (typeof pfvOnPage === "function" && pfvOnPage() && typeof pfvNew === "function") { pfvNew(); return; }
  newProfile();
  $("settings-modal").classList.add("editing");
});
// The drill-down's only way back to the list; inert above 700px, where the
// button itself stays hidden.
$("pf-back").addEventListener("click", () => {
  $("settings-modal").classList.remove("editing");
  renderProfileList();
});
$("pf-delete").addEventListener("click", () => deleteProfile(selectedProfileName()));
$("pf-duplicate").addEventListener("click", duplicateProfile);
$("pf-stale-reload").addEventListener("click", reloadStaleProfile);
// The GitHub hint follows the GitHub and Tokens blocks, so every edit re-derives
// the work-mode display (syncPfMode is display only and cheap).
for (const ev of ["input", "change", "click"]) $("manage").querySelector(".ped").addEventListener(ev, syncPfMode);
// And the keep-websites question follows every edit that can add or remove the first binding (a token ticked, a GitHub owner typed,
// open access switched): paintPfKeep reads the whole draft and rebuilds the panel only when what it shows changed.
for (const ev of ["input", "change"]) $("manage").querySelector(".ped").addEventListener(ev, paintPfKeep);
// The two "+ add" buttons append a blank row of the matching kind and hand
// focus to its name field, so typing the variable name is the very next thing
// that happens.
function addEnvRow(kind) {
  pfEnvRows.push({ key: "", value: "", kind });
  renderEnvRows($("pf-env-rows"), pfEnvRows, () => setDialogError("settings-modal", rowError(pfEnvRows)));
  const rows = $("pf-env-rows").querySelectorAll(".kvrow");
  const last = rows[rows.length - 1];
  if (last) last.querySelector(".k").focus();
}
$("pf-env-add").addEventListener("click", () => addEnvRow("literal"));
$("pf-secret-add").addEventListener("click", () => addEnvRow("secret"));
$("pf-egress-open").addEventListener("change", () => {
  $("pf-egress-open-warn").hidden = !$("pf-egress-open").checked;
});
// Re-scope the option list when the agent binary changes.
$("pf-bin").addEventListener("input", () => {
  renderPfOptions(readForm().options, true);
  syncPfReplyable();
});
// The args decide what an unset Permission mode runs (pfPermUnsetLabel): redraw the options as they change.
$("pf-args").addEventListener("input", () => {
  renderPfOptions(readForm().options, true);
});
$("pf-cwd").addEventListener("change", () => {
  $("pf-cwd-custom").hidden = $("pf-cwd").value !== "__custom__";
  pfFillCopyDir();
  syncPfMode();
});
$("pf-cwd-custom").addEventListener("change", () => { pfFillCopyDir(); syncPfMode(); });
for (const r of document.querySelectorAll('input[name="pf-mode"]')) {
  r.addEventListener("change", () => {
    pfFillCopyDir();
    syncEditorActions();
  });
}
// The merge switch (#370), the same rules as the profile page's form: it needs automatic return (unchecking that unchecks
// and disables it), checking it opens the warning for the folder to copy, Cancel unchecks it, Turn on records the repo.
$("pf-clone-autoreturn").addEventListener("change", () => {
  const on = $("pf-clone-autoreturn").checked;
  if (!on) pfMergeAckRepo = "";
  paintPfMerge(on, on && $("pf-clone-merge").checked);
});
$("pf-clone-merge").addEventListener("change", async () => {
  const cb = $("pf-clone-merge");
  if (!cb.checked) { pfMergeAckRepo = ""; return; }
  const got = await wmMergeTurnOn(pfCwdValue($("pf-cwd").value, $("pf-cwd-custom").value), cdAskMergeHome);
  pfMergeAckRepo = got.ackRepo;
  cb.checked = got.mergeHome;
});
$("pf-copy-gh-link").addEventListener("click", (e) => {
  e.preventDefault();
  $("pf-gh-block").scrollIntoView({ block: "center" });
  $("pf-gh-add").focus();
});
$("pf-account").addEventListener("change", () => { syncPfAccountWarn(); paintPfImports(); });
$("pf-imports").addEventListener("change", paintPfImports);
// pf-runtime's own change is handled by renderPfRuntime's buildSeg onChange —
// a .seg is buttons, not a form control, so it has no native "change" event.
// workspacesCache backs the tier-aware re-render: switching Runtime must be able
// to re-evaluate which directories are selectable without another round trip.
let workspacesCache = [];

async function loadWorkspaces() {
  try {
    workspacesCache = (await api("/api/workspaces")) || [];
    // Refresh whatever depends on it: the picker's idle rows/caption (it skips
    // them while a fuzzy query is being searched, so a search in flight is never
    // clobbered by a background workspaces refresh) and the unboxable-workspace
    // warning, which looks workspacesCache up by path.
    if (spawnWsPicker) spawnWsPicker.refresh();
    updateRuntimeWarning();
  } catch (_) {}
}

// --- spawn workspace picker (D5) --------------------------------------------
// The New session dialog's Workspace field is one createWsPicker (wspicker.js),
// the same factory the profile page's Workspace block builds for itself. The
// reasoning for why the picker's state is its own and not dirpicker.js's
// module globals, and why value() is the resolved folder and never the raw
// search text, lives with the factory.
let spawnWsPicker = null;

// Where the field's prefilled value came from (spawnCwdChoice's source: "profile", "last", "config", "default") and what that value
// was. On the desktop the help line under the field names the source for as long as the field still holds that value
// (frames M4.1 and M4.2); a pick or typing something else drops it. "" is no claim (a Duplicate's folder, a carried-over one).
let spawnWsSource = "", spawnWsPrefill = "";

// On the desktop (frame M4.3) the list sits inside the dialog under the field, "Last used" first; on the phone it is
// the fixed-position list it always was.
function initSpawnWsPicker() {
  const input = $("spawn-ws-input");
  const list = $("spawn-ws-list");
  if (!input || !list) return;
  spawnWsPicker = createWsPicker({
    input, list, onPick: onSpawnCwdChanged, onNote: setSpawnWsNote,
    inline: drawerDesktop,
    lastUsed: () => { const l = loadLastSpawn(); return l && typeof l.cwd === "string" ? l.cwd : ""; },
    // Desktop (#343 slice 4): each folder's path under its name, the added workspace roots, and the Recent group first.
    paths: drawerDesktop,
    recents: () => (drawerDesktop() ? loadRecentWorkspaces() : []),
    locked: () => !!globalThis.spawnResume,
    idleText: spawnWsCaption,
    // The one line under the field: what Start here does to the workspace roots (wspicker.js's wsCheckLine). Desktop only. The
    // phone asks too (R2), but only its box line, its reach box and its start line read the answer (spawnPhoneGitRepo, tierPhoneConvertNow).
    onCheck: setSpawnWsCheck, checkOn: () => true,
    // The project folders found outside home (spec 6.8) are offered on the desktop only, under the project roots.
    otherPlaces: drawerDesktop,
    filter: (path) => { const f = spawnVMFilterFor(spawnWhere().runtime || "", spawnVMFilter); return f ? f(path) : true; },
  });
  input.addEventListener("input", hideSpawnNotShared);
}

// On a Mac the picker offers only folders the box VM can see (applied rw shares from /api/vm-folders). null = no filtering: not a
// Mac, the list could not be read, or the VM sees everything. The server still enforces either way.
let spawnVMFilter = null;
const spawnVMLatest = spawnLatest();
// syncSpawnVMFilter: the filter and its help line follow the selected runtime (spec I4): a host session needs no VM folder. An open
// list is redrawn, so a filter that arrives (or a runtime that changes) after the list opened shows at once.
function syncSpawnVMFilter() {
  const help = $("spawn-ws-vmhelp");
  const on = !!spawnVMFilterFor(spawnWhere().runtime || "", spawnVMFilter);
  if (help) {
    if (on) help.textContent = SPAWN_VM_SEES_HELP;
    help.hidden = !on;
  }
  if (spawnWsPicker) spawnWsPicker.refresh();
}
async function loadSpawnVMFilter() {
  const mine = spawnVMLatest.next();
  spawnVMFilter = null;
  syncSpawnVMFilter();
  if (!(globalThis.vmFoldersOn === true)) return;
  let view = null;
  try { view = await api("/api/vm-folders"); } catch (_) { return; }
  if (!spawnVMLatest.current(mine)) return; // a newer open of the dialog asked again: this answer is stale
  spawnVMFilter = vmShareFilter(view);
  syncSpawnVMFilter();
}

// The /api/workspace/check answer for the folder in the field, null while there is none. The phone asks too (R2), read-only,
// for three things only: the box line (updateTierExplain) and the reach box (renderSpawnReach), both through spawnPhoneGitRepo, and the
// start line (tierPhoneConvertNow), so they can say a git folder is worked on in a private copy. Everything else reads it on the desktop only.
// The line under the field and the Start gate are both drawn from it and the tier on screen (wsCheckLine / wsCheckBlock), so a
// tier switch redraws them without another read. A clone card starts in the project's own copy and never adds a root, so
// it shows no line and blocks nothing.
let spawnWsCheck = null;
// spawnAddsRoot: whether a Start from the New session form may add its folder as a workspace root. Desktop only: the phone
// shows no line saying what Start would open (#340 freeze), and a reach must never be granted without one.
function spawnAddsRoot() {
  return drawerDesktop() && !globalThis.spawnResume;
}
function spawnWsCheckOn() { return drawerDesktop() && !!spawnWsCheck && !spawnWhere().clone; }
// spawnWsCheckBlock: why Start waits (syncSpawnGate reads it), "" when it need not.
// The words are the line's own (spawnFolderLine), so Start and the line under Folder never say two things.
function spawnWsCheckBlock() { return spawnWsCheckOn() && wsCheckBlock(spawnWsCheck, spawnCurrentTier()) !== "" ? spawnFolderLine().text : ""; }
// spawnFolderLine: the desktop's one line under Folder, from the server's answer and the page's own check (wspicker.js wsFolderLine).
function spawnFolderLine() {
  const own = spawnLocalRefusal(), c = spawnWsCheck;
  if (c && !c.exists && dkFolderToMake(dkDesk, c.path)) return { kind: "none", text: "", share: false };
  return wsFolderLine({
    check: spawnWsCheck, on: spawnWsCheckOn(), tier: own ? "box" : spawnCurrentTier(), local: own ? own.reason : "",
    home: window.HOME_DIR || "", cwd: getCwd(), copy: tierStartLineShown() !== "", locked: !!globalThis.spawnResume,
  });
}
function setSpawnWsCheck(check) {
  spawnWsCheck = check;
  renderTierPick(); // a git folder turns Box · in place off and the clone card into the conversion (the check carries git_repo)
  paintSpawnAcctHint(); // the account line reads the card that call just pre-selected (spawnWhere)
  paintSpawnWsCheck();
  paintRuntimeWarn(); // a folder the box VM cannot see is known from this answer (#424)
  updateTierExplain(); // the phone's box line names the copy of the repo it found
  renderSpawnReach(); // the check answer arrives after the first paint: the reach box names the copy of the repo it found
  syncSpawnGate();
}
function paintSpawnWsCheck() {
  const el = $("spawn-ws-check");
  if (!el) return;
  const line = drawerDesktop() ? spawnFolderLine() : null;
  if (!line || line.kind === "none") {
    el.hidden = true;
    el.className = "spawn-ws-check";
    el.replaceChildren();
    return;
  }
  const kids = [];
  const text = document.createElement("span");
  text.textContent = line.text;
  kids.push(text);
  if (line.share) {
    // The folder to share is the one the root would be (the repo top), as the line names it. The card opens prefilled; the
    // user adds it there (a share is the user's call, not a side effect of a click here).
    const share = spawnWsCheck.add_root_path || spawnWsCheck.path || "";
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn btn-sm";
    btn.textContent = "Share this folder…";
    const listOnly = line.listOnly === true; // listed and not applied: its fix is Apply, and an add card would be a mode change (#424)
    btn.onclick = () => {
      spawnShareDraftSave(); // the form comes back when the Apply that follows is done (#387)
      closeDialog("spawn-modal");
      openSettings("vmfolders");
      if (!listOnly) openVMFoldersAdd(share, "rw", "spawn");
    };
    kids.push(btn);
  }
  el.className = "spawn-ws-check ck-" + line.kind;
  el.hidden = false;
  el.replaceChildren(...kids);
}

// The M9.9 refusal under the Workspace field: the line, and a "Share this folder…" button that closes the dialog and opens
// Settings > VM folders with the add card prefilled (M9.9b). Editing the field clears it. The button keeps the form: it saves the
// share draft (spawnShareDraftSave) and closes only the dialog.
function showSpawnNotShared(body) {
  const box = $("spawn-notshared"), input = $("spawn-ws-input");
  if (!box) return;
  const b = body || {};
  const row = $("spawn-ws-row");
  if (row) row.classList.add("ns-on"); // the caption line gives way: input, error, button, help (M9.9)
  const line = document.createElement("div");
  line.className = "field-error spawn-ns-line";
  if ((b.pending === true || b.read_only === true) && b.error) line.textContent = spawnNotSharedLine(b);
  else {
    const code = document.createElement("code");
    code.textContent = b.path || "";
    line.append(code, spawnVMWords("", "not_shared") + SPAWN_NOT_SHARED_TAIL);
  }
  const btn = document.createElement("button");
  btn.type = "button";
  btn.className = "btn btn-sm";
  btn.textContent = "Share this folder…";
  btn.onclick = () => {
    // Only the dialog closes: the submit's own close clears the name and the first message, which is what the draft is for (#387).
    spawnShareDraftSave();
    closeDialog("spawn-modal");
    openSettings("vmfolders");
    // A folder already listed (shared read-only, or added and not applied) gets the list only: an add card would preselect a mode
    // for it, and Add would switch the user's share with no note (#424 host review). Its fix is a row in the list, or Apply.
    if (b.read_only !== true && b.pending !== true) openVMFoldersAdd(b.path || "", spawnShareMode(b), "spawn");
  };
  box.replaceChildren(line, btn);
  box.hidden = false;
  if (input) { input.classList.add("is-invalid"); input.setAttribute("aria-invalid", "true"); }
}
function hideSpawnNotShared() {
  const box = $("spawn-notshared"), input = $("spawn-ws-input");
  if (box && !box.hidden) { box.hidden = true; box.replaceChildren(); }
  const row = $("spawn-ws-row");
  if (row) row.classList.remove("ns-on");
  if (input) { input.classList.remove("is-invalid"); input.removeAttribute("aria-invalid"); }
}

// ---- the next step a refused start carries (#425) -------------------------------------------------------------------------------
// A refusal's body says {error, code, next: {kind, ...}}; spawnform.js turns it into one control (spawnNextControl). The dialog draws
// it after the refusal's line in #spawn-err; a Restart refusal gives the desktop toast the same control as its link. Every string from
// the server or a box (the sentence, the command, the session names) reaches the page by textContent.

// The row holding the dialog's control, while there is one: the next Start clears it with the line it belongs to.
let spawnNextRow = null;
let spawnRefusalShown = ""; // the line as shown (a restart_serve line is longer than the sentence spawnUnavailMsg holds): what the next Start clears
let spawnRefusalSeq = 0; // a restart_serve line is completed after a fetch; a newer refusal or a new Start ends the older one

// spawnRestartCommand: the command that restarts this serve, from /api/config-state (the config banner's own source). "" for a
// hand-run serve, and when the answer does not come: the line then says the hand-run words.
async function spawnRestartCommand() {
  try {
    const st = await api("/api/config-state", { timeoutMs: 4000 });
    return st && typeof st.restart === "string" ? st.restart : "";
  } catch (_) { return ""; }
}

// spawnNextCopy: copies a command, and says whether it worked.
function spawnNextCopy(text) {
  copyText(text, (ok) => showToast(ok ? "Command copied" : "Could not copy. Select the command and copy it.", { error: !ok }));
}

// spawnNextEndList: the sessions the confirm lists, one line each, as text.
function spawnNextEndList(names) {
  const ul = document.createElement("ul");
  ul.className = "spawn-end-list";
  for (const n of names) {
    const li = document.createElement("li");
    li.textContent = n;
    ul.appendChild(li);
  }
  return ul;
}

// askEndSessions(opts): the End sessions confirm (spawnEndConfirm's options): the names are drawn as a list of text, never markup.
function askEndSessions(opts) {
  return askChoice(Object.assign({}, opts, { names: undefined, wide: false, extra: spawnNextEndList(opts.names || []) }));
}

// endBoxSessions(box): the "End this box's sessions…" button of a dropped-guard warning (#425; resline.js, steerrail.js). The live sessions
// of that box in the page's list, one confirm naming them (Cancel has focus), then each ends: one that ended meanwhile is not an error. Nothing is
// started: the next start gets a fresh box. A box with no live session (the list moved on), or a second press while this runs, does nothing.
let endBoxBusy = false;
async function endBoxSessions(box) {
  if (endBoxBusy) return false;
  const list = boxSessionsOf({ box }, lastSessions);
  if (!list.length) return false;
  endBoxBusy = true;
  try {
    if ((await askEndSessions(spawnEndConfirm(list, "End sessions"))) !== "confirm") return false;
    await killSessions(list.map((x) => x.id), { skipGone: true });
    return true;
  } finally { endBoxBusy = false; }
}

// spawnNextDeps(o): what spawnNextRun calls. o.resubmit starts the refused thing again; o.inFlight says one is under way; o.inDialog is
// the New session dialog, which gives way to a page that shows a progress or a setting (the draft of the first message is kept).
function spawnNextDeps(o) {
  const inDialog = o.inDialog === true;
  return {
    inFlight: o.inFlight,
    ask: askEndSessions,
    kill: (ids) => killSessions(ids, { skipGone: true }), // one that ended meanwhile is not an error: the goal is met
    resubmit: o.resubmit,
    // The image banner's own confirm and job. Its progress shows in the banner, behind a modal: the dialog closes once a job runs.
    setupImage: async () => {
      await imageBannerSetup();
      if (inDialog && typeof imageBannerJob !== "undefined" && imageBannerJob && imageBannerJob.state === "running") {
        if (!globalThis.spawnResume) spawnPromptKeep($("spawn-prompt").value);
        closeDialog("spawn-modal");
      }
    },
    // Settings > VM folders, where Apply is; the New session form comes back filled in after the Apply (the share draft, #387).
    openFolders: async () => {
      if (inDialog) spawnShareDraftSave();
      if ((await openSafetyHome("vmfolder", {})) && inDialog) closeDialog("spawn-modal");
    },
    report: () => openBugReport(),
    copy: spawnNextCopy,
  };
}

// spawnNextButton(ctl, run): the control as a kit button (a link for the doc). `run` is awaited; the button stays off while it runs and,
// when a start is in flight after it (Try again, End and start), until that start ends (spawnNextEnable).
function spawnNextButton(ctl, run) {
  if (ctl.act === "link") {
    const a = document.createElement("a");
    a.className = "btn btn-sm";
    a.href = ctl.href;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    a.textContent = ctl.label;
    return a;
  }
  const b = document.createElement("button");
  b.type = "button";
  b.className = "btn btn-sm";
  b.textContent = ctl.label;
  b.onclick = async () => {
    b.disabled = true;
    try { await run(ctl); } finally { if (!spawnBusy) b.disabled = false; }
  };
  return b;
}

// spawnNextEnable: a start ended: its control (still on the line when the start left it alone) can be pressed again.
function spawnNextEnable() {
  if (spawnNextRow && spawnNextRow.isConnected) for (const b of spawnNextRow.querySelectorAll("button")) b.disabled = false;
}

// spawnNextClear: a new Start begins; the control goes with the line it belonged to.
function spawnNextClear() {
  spawnRefusalSeq++;
  const err = $("spawn-err");
  // The line is still the one this file drew (a control after it only adds text): a note someone else wrote there is not ours to clear.
  if (spawnRefusalShown !== "" && err && err.textContent.startsWith(spawnRefusalShown)) setDialogError("spawn-modal", "");
  spawnRefusalShown = "";
  spawnNextRow = null;
}

// spawnShowRefusal(line, body): the dialog's error line, then the one control the refusal's `next` names. restart_serve has no
// button: the line gets the config banner's restart words (and a Copy for the command, which only copies).
function spawnShowRefusal(line, body) {
  const seq = ++spawnRefusalSeq;
  spawnNextRow = null;
  spawnRefusalShown = String(line == null ? "" : line);
  setDialogError("spawn-modal", line);
  const err = $("spawn-err");
  if (!err) return;
  const draw = (ctl) => {
    const row = document.createElement("div");
    row.className = "spawn-next";
    row.appendChild(spawnNextButton(ctl, (c) => spawnNextRun(c, spawnNextDeps({
      inDialog: true,
      inFlight: () => spawnBusy,
      resubmit: () => { const f = $("spawn"); if (typeof f.requestSubmit === "function") f.requestSubmit(); else f.dispatchEvent(new Event("submit", { cancelable: true })); },
    }))));
    err.appendChild(row);
    spawnNextRow = row;
  };
  if (spawnNextKind(body) === "restart_serve") {
    spawnRestartCommand().then((cmd) => {
      if (seq !== spawnRefusalSeq || err.textContent !== line) return; // a newer line is on the screen
      spawnRefusalShown = spawnRestartRefusalLine(line, cmd);
      setDialogError("spawn-modal", spawnRefusalShown);
      if (cmd) draw({ label: "Copy", act: "copy", command: cmd });
    });
    return;
  }
  const ctl = spawnNextControl(body);
  if (ctl) draw(ctl);
}

// spawnWsCaption: the steady-state line under the field: the plain "N project roots · type to filter · ↵ to pick", with
// where the value came from in front of it while the field holds that value, on the desktop only.
function spawnWsCaption(count) {
  if (globalThis.spawnResume) return SPAWN_RESUME_TIED;
  const named = drawerDesktop() && spawnWsSource !== "" && spawnWsPicker && spawnWsPicker.value() === spawnWsPrefill;
  return spawnWsNoteFor(named ? spawnWsSource : "", count, spawnWsPrefill);
}

// setSpawnCwd writes the canonical cwd and the field's displayed value together
// — a pick, a resolved path, a profile's default_cwd, or the last-spawn
// fallback. It does not call onSpawnCwdChanged: its callers do. `source` is
// where a prefilled value came from (spawnCwdChoice); no source claims nothing.
function setSpawnCwd(path, source) {
  if (globalThis.spawnResume) return; // a past conversation's folder is spawnResumeBegin's alone
  spawnWsSource = source || "";
  spawnWsPrefill = path || "";
  if (spawnWsPicker) spawnWsPicker.set(path);
}
// getCwd is the picker's value: the resolved directory, never the half-typed query.
function getCwd() {
  if (globalThis.spawnResume) return globalThis.spawnResume.cwd;
  return spawnWsPicker ? spawnWsPicker.value() : "";
}
// Called on every cwd change (typing an absolute path, a pick, a resolve, a
// profile default, the last-spawn fallback) so the box/host copy and the
// unboxable-workspace warning never lag behind what will actually be spawned.
function onSpawnCwdChanged() {
  renderTierPick(); // the cards name the workspace, and a clone profile's pre-selection follows it
  paintSpawnAcctHint(); // the account line reads the card that call just pre-selected (spawnWhere)
  hideSpawnNotShared();
  updateTierExplain();
  updateRuntimeWarning();
}

// The picker's caption under the field (its own idle line, or what a search found).
function setSpawnWsNote(text) {
  const el = $("spawn-ws-note");
  if (el) el.textContent = text || "";
}
// updateTierExplain: the phone's lines under the Containment seg (spec §12): the picked card's one line, and on Host the credentials
// line, Uses and Left out. They are the desktop cards' own (tierModel and tierPhoneLines), so the two cannot drift. A git folder
// the phone's workspace check found shows the copy card's line, since Start makes a private copy of it (spawnPhoneGitRepo); a
// profile that already holds a copy shows it too. One div of text per line, never innerHTML. Called everywhere the cwd or the tier
// can change (a pick, a resolve, applyProfileCwd, a tier switch via onSpawnCwdChanged/updateRuntimeWarning). No box layer or no
// profile: nothing to say.
function updateTierExplain() {
  const box = $("tier-explain");
  if (!box) return;
  const p = currentProfile();
  if (!boxRuntime || !p) {
    box.replaceChildren();
    spawnOwnLoginShown("phone", null);
    return;
  }
  const repo = spawnPhoneGitRepo();
  const host = spawnCurrentTier() === "host";
  const own = spawnOwnLoginPicked();
  const m = tierModel({
    profile: p, cwd: getCwd(), home: window.HOME_DIR || "", short: shortPath,
    picked: host ? "host" : (p.clone_of ? "clone" : "box"),
    git: repo ? { repo } : null,
    ownLogin: own, conns: awscEntries,
  });
  spawnOwnLoginShown("phone", host ? own : null); // C3: a phone Host start sends the list these lines show
  box.replaceChildren(...tierPhoneLines(m).map((text) => {
    const line = document.createElement("div");
    line.textContent = text;
    return line;
  }));
}
// spawnPhoneGitRepo: the repo the workspace check found for the folder in the field, "" when the phone has nothing to say about
// a copy. Phone only (R2): the desktop reads the check through the cards and the copy dialog. "" too when the profile already
// holds a copy (clone_of: the session runs in it, not in a new one), when the form is on the host, or when there is no
// answer or the folder is not git. The phone sends no clone choice: Start on a git folder is refused (needs_copy) and the
// private-copy dialog makes the copy, so this is only what the box line and the reach box tell beforehand.
function spawnPhoneGitRepo() {
  if (drawerDesktop() || !spawnWsCheck || spawnCurrentTier() !== "box") return "";
  const p = currentProfile();
  if (p && p.clone_of) return "";
  return spawnCopyPossible() ? spawnWsCheck.git_repo : "";
}
// spawnCopyPossible: whether the check's git folder can be copied at all, so a line or a row may promise a private copy. A linked
// worktree and a repo at the home folder never are (the server refuses to box them and the private-copy dialog offers Host only):
// the dialog's own verdict (copyDialogModel hostOnly, from the check as cdRefusalFromCheck reads it), not a second copy of the rule.
// False for a folder that is not git, and for a check without the server's git_home verdict.
function spawnCopyPossible() {
  const refusal = cdRefusalFromCheck(spawnWsCheck);
  return !!refusal && !copyDialogModel(refusal, null, null, null).hostOnly;
}

// boxRuntime is the isolation runtime the daemon detected ("runc"/"sysbox-runc"),
// or "" when containment is unavailable. Empty means every session is host tier,
// and the tier chooser is hidden rather than offering a choice that does nothing.
let boxRuntime = "";
// boxUnavailableReason: why boxRuntime is "" when the containment layer failed
// to build (/api/meta box_unavailable_reason, a plain sentence such as "Docker
// is not installed"), "" otherwise. It only explains; the profile page reads it.
let boxUnavailableReason = "";
// boxDaemonReason: why a box layer that EXISTS cannot be used right now (/api/meta
// box_daemon_reason, a plain sentence such as "Docker is not running"), "" when it
// can. Unlike the reason above, boxRuntime stays set, so no default flips to the host
// tier; the pages only explain.
let boxDaemonReason = "";
// boxNextStep / boxInstallUrl: /api/meta box_next_step (one sentence for what to do about Docker now, with its backticks)
// and box_install_url (a link, Linux only). "" when the server sends none (the fields are absent then), and every Docker
// sentence on the page keeps its own words. applyBoxMeta sets all five box globals from one answer.
let boxNextStep = "";
let boxInstallUrl = "";
// applyBoxMeta: the box fields of one /api/meta answer. A missing key reads as "".
function applyBoxMeta(meta) {
  const m = meta && typeof meta === "object" ? meta : {};
  boxRuntime = m.box_runtime || "";
  boxUnavailableReason = m.box_unavailable_reason || "";
  boxDaemonReason = m.box_daemon_reason || "";
  boxNextStep = m.box_next_step || "";
  boxInstallUrl = m.box_install_url || "";
  // Read with the box fields, so New session's refresh on open has the server's current answer (it caches the detection 60 s).
  const before = typeof ownLogins !== "undefined" && Array.isArray(ownLogins) ? ownLogins.join(",") : "";
  ownLogins = Array.isArray(m.own_logins) ? m.own_logins.filter((k) => k === "github" || k === "aws") : [];
  // C3: an open New session on Host draws its Host lines again, so the list a start sends stays the one on screen.
  if (ownLogins.join(",") !== before && typeof spawnOwnLoginsChanged === "function") spawnOwnLoginsChanged();
}
// ownLogins: the credential kinds this machine has its own login for (/api/meta own_logins, #414 §11): "github", "aws". The Host card
// says "your login" for the server's default (GitHub only); Change offers every kind the project binds, detected or not (spawnpanel.js spawnOwnLogin*).
let ownLogins = [];
// bundleImports: /api/bundle/imports exists on this instance (/api/meta
// bundle_imports). The route is only registered when the CLAUDE.md bundle is on,
// so with this false the page does not ask (it would answer 404 on every load).
let bundleImports = false;
// cloneUnavailable: why this instance cannot run private copies (/api/meta
// clone_unavailable), "" when it can. It only explains; a profile that is a
// copy still opens, saves and shows as one (wmCardState).
let cloneUnavailable = "";
// metaLoaded: /api/meta has answered at least once. boxRuntime is "" both for a
// box-less instance and before meta loads, so "no containment here" may only be
// concluded after a positive answer (see readForm); until then it fails closed.
let metaLoaded = false;
// configCwd: the config's top-level default_cwd (/api/meta default_cwd, the folder `culibox init` asked for), "" when
// unset. New session opens on it when the profile has no folder of its own and was not started before (spawnCwdChoice).
let configCwd = "";

// The last spawn is remembered only to PRE-FILL the form, never to act on its
// own: the form is always shown, so a stale value can be seen and changed
// before anything starts.
const LAST_SPAWN_KEY = "agent-box:lastSpawn";
// The profile the copy dialog made for a start that then failed ({agent}): New session opens on it next time, so the copy is easy to
// get back to. Not the last spawn and not a recent: nothing was started, so Welcome stays. A successful start clears it.
const SPAWN_TRIED_KEY = "agent-box:spawnTried";
// The New session picker's Recent group (#343 slice 4): the folders the last sessions started in, newest first, in this
// browser. wspicker.js owns the format (wsRecentsRead, wsRecentsPush); nothing stored reads as the last spawn's folder.
const RECENT_WS_KEY = "agent-box:recentWorkspaces";
function loadRecentWorkspaces() {
  let raw = null;
  try { raw = localStorage.getItem(RECENT_WS_KEY); } catch (_) {}
  const l = loadLastSpawn();
  return wsRecentsRead(raw, l && typeof l.cwd === "string" ? l.cwd : "");
}

function loadSpawnTried() {
  if (!drawerDesktop()) return ""; // the phone keeps no tried profile (F4: text fixes, the check and the gate only)
  try {
    const v = JSON.parse(localStorage.getItem(SPAWN_TRIED_KEY) || "null");
    return v && typeof v.agent === "string" ? v.agent : "";
  } catch (_) {
    return "";
  }
}

function loadLastSpawn() {
  try {
    const v = JSON.parse(localStorage.getItem(LAST_SPAWN_KEY) || "null");
    return v && typeof v.agent === "string" ? v : null;
  } catch (_) {
    return null;
  }
}

// --- the "+ New session" button ----------------------------------------------
// The rule: one click spawns directly only when oneClickPlan says "spawn" (#397); otherwise the form. Under containment the
// workspace is the box's only writable mount, so choosing it IS choosing what the agent can reach. The Desk button (desk.js
// deskClick) starts without the form only when the form would show nothing beyond its normal preview for that start: a box
// profile, a folder that is already a workspace root, not a git folder, no permission warning, no locked store, a box layer
// ready (oneclick.js has the whole list). Start on a saved prompt (savedspawn.js svStart) asks the same plan. Every other start, and
// every other button, goes through the form and its confirmations.

// spawnSession is the single POST path for every agent spawn, so "last used"
// and the undo toast are recorded in exactly one place. spawnShellIn
// deliberately does NOT route through here: a quick shell must never become
// what "+ New session" does.
//
// opts.resume: the start continues a past conversation: req is {place, id, form?} for /api/past-sessions/resume, and it leaves no "last
// used" choice. opts.stay: the page that is open has nothing to ask and stays up until the session is there (a refused resume is said on
// its row); openTerminal closes it then.
async function spawnSession(req, opts) {
  opts = Object.assign({}, opts, opts && opts.resume === true ? { record: false } : {});
  // The new session's pane must be on screen, not behind a page. A page that asks about unsaved changes is answered
  // BEFORE anything starts: Keep editing spawns nothing (null; onCreated does not run, so the spawn dialog stays open
  // with its form) and the question is never asked a second time when openTerminal closes the page again. With nothing
  // to ask closePage answers true and the POST goes out in this same tick.
  const left = opts.stay === true || closePage();
  if (left !== true && (left === false || !(await left))) return null;
  const s = await api(opts.resume === true ? "/api/past-sessions/resume" : "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(req),
  });
  if (opts.onCreated) opts.onCreated(s);
  // opts.record === false: this start is no "successful start" (a host login in an account's own folder): it writes no last
  // spawn, recent folder, recent profile or remembered choice, so nothing that reads those (New session defaults, Welcome) sees it.
  if (opts.record !== false) {
    // A start worked: the profile a failed try left to come back to (spawnTried) is no longer needed. Its own try.
    try { localStorage.removeItem(SPAWN_TRIED_KEY); } catch (_) {}
    // Read before the last spawn is rewritten: an empty recents list falls back to the previous last folder. A convenience:
    // nothing here may stop the session from opening.
    let recents = null;
    try { recents = wsRecentsPush(loadRecentWorkspaces(), req.cwd || ""); } catch (_) {}
    try {
      localStorage.setItem(LAST_SPAWN_KEY, JSON.stringify({ agent: req.agent, cwd: req.cwd || "" }));
    } catch (_) {}
    // The New session dialog also remembers this profile's model, effort and account (U2), on the desktop only (the phone keeps
    // today's behaviour). Its own try: a full storage must not cost the writes around it, nor the session.
    if (opts.remember === true && drawerDesktop()) {
      try {
        // A legacy bypass bool the Permission mode control owns (Bypass in its older form) is never recorded: the mode is the
        // control the user sees, so one start carries one note for it, not two.
        const prof = profiles.find((x) => x.name === req.agent);
        const kept = Object.assign({}, req.options || {});
        if (prof && enumOwnsLegacyBypass(prof.options, prof.bin)) {
          for (const o of prof.options) if (o && o.bypass === true) delete kept[o.key];
        }
        const store = spawnChoicesRecord(spawnChoicesRead(localStorage.getItem(SPAWN_CHOICES_KEY)), req.agent, kept, req.account || "", Date.now());
        localStorage.setItem(SPAWN_CHOICES_KEY, JSON.stringify(store));
      } catch (_) {}
    }
    // Its own try: a full storage must not cost the last-spawn write above.
    if (recents) try { localStorage.setItem(RECENT_WS_KEY, JSON.stringify({ v: 1, paths: recents })); } catch (_) {}
    {
      const st = deskStorage();
      writeRecent(st, pushRecentProfile(readRecent(st), req.agent));
    }
  }
  await refreshSessions();
  // A Start that added a root: the page learns it before the pane opens, so the new session's Files dock follows its folder.
  if (s.root && s.root.added === true) {
    await Promise.all([
      typeof loadWorkspaces === "function" ? loadWorkspaces() : null,
      typeof loadWorkspaceRoots === "function" ? loadWorkspaceRoots() : null,
    ]);
  }
  if (typeof tabsRetake === "function") tabsRetake(s); // a Resume goes on in the place of the ended session, and another page may have been there first
  openTerminal(s.id, s.name);
  // Either way the user hears about the root: a folder Files, git and search can now open is never added in silence.
  if (s.root && s.root.added === true && s.root.path) {
    showToast(s.root.path + " is now a workspace root. Remove it in Settings › Workspace roots.");
  }
  if (s.root && s.root.added === false && s.root.path) {
    showToast("Session started. " + s.root.path + " was not added as a workspace root: " + (s.root.reason || "unknown reason") + ".", { warn: true });
  }
  // A line the server wants said once at start (Desk's guides could not be refreshed), warn-styled, whatever opts.toast says.
  if (s.start_notice) showToast(s.start_notice, { warn: true });
  if (opts.toast !== false) {
    // Report the directory the SERVER chose, not the one requested.
    const where = s.cwd || req.cwd;
    showToast((opts.resume === true ? "Resumed" : mobileActive(window.innerWidth) ? "Spawned" : "Started") + ' "' + (s.name || s.id) + '" in ' + (where ? shortPath(where) : "the default dir") + toastDropsSuffix(s.bundle_drops, s.runtime) + toastCloneSuffix(s) + toastReturnSuffix(s) + toastHostReturnSuffix(s) + toastKeptSuffix(s),
      { undo: () => killSession(s.id), warn: cloneLevel(s.clone) === "warn" });
    markHostNotHomeSeen(s.host_return);
  }
  return s;
}

// syncRuntimeField shows the tier chooser only when containment is actually
// available. With no box layer every session is host tier anyway, and offering
// a choice that changes nothing would be a lie.
//
// The chooser opens on the tier the SELECTED PROFILE runs under (server-resolved
// in ProfileView.runtime), not on a fixed "box". It used to hard-code box on
// every open and the submit always sent that value, so a profile saved as host —
// and even an instance whose default_runtime is host — was overridden on every
// spawn and the setting could never take effect. It is still not sticky: the
// value comes from the profile each time, never from the last spawn, and a
// profile that declares nothing still resolves to contained.
function syncRuntimeField() {
  const row = $("runtime-row"), seg = $("runtime-seg");
  if (!row || !seg) return;
  const shown = boxRuntime || globalThis.spawnResume ? "" : "none"; // where a past conversation runs is always said
  row.style.display = shown;
  // The box/host explainer only makes sense alongside an actual choice —
  // with no box layer every session is host tier anyway (see the comment
  // above), so it is hidden together with the row that offers the choice.
  const explain = $("tier-explain");
  if (explain) explain.style.display = shown;
  const value = spawnRuntimeDefault(currentProfile(), boxRuntime, getCwd(), window.HOME_DIR || "");
  buildSeg(seg, runtimeSegChoices(), value, tierSegChanged);
  tierReset(); // a profile change forgets the card the user picked
  spawnOwnLoginReset(); // and which kinds were put on this machine's login (#375)
  renderTierPick();
  updateRuntimeWarning(); // whether the picked cwd is boxable depends on the tier too
}

// syncSpawnAccount offers the Agent account select for a claude profile when
// there is more than the default account to choose from. It starts on the
// Duplicate's account when one is given, else the profile's own (ruling C2:
// the default is the explicit "default", so picking it overrides a pinned
// profile for this run). Painted from the cache at once; the fetch behind it
// repaints the select only when the set of accounts changed, keeping the user's
// pick, and repaints the account hint either way (a login_state can change
// with the same names).
// openSpawnDialog sets #agent programmatically (no change event), so it calls
// this itself, like syncRuntimeField.
function syncSpawnAccount(prefillAccount) {
  const before = acctChoices(accountsCache, "").join(",");
  paintSpawnAccount(prefillAccount);
  fetchAccounts().then(() => {
    acctLoginWatch(); // the hint reads default's login too, and its check can still run
    if (acctChoices(accountsCache, "").join(",") === before) {
      // Same names, so the select stays; but a login_state can have changed (the store locked or unlocked since the last fetch),
      // and the account hint and the reach box's Account row read it.
      paintSpawnAcctHint();
      renderSpawnReach();
      return;
    }
    paintSpawnAccount($("spawn-account-row").hidden ? prefillAccount : $("spawn-account").value);
    spawnSyncValues(true); // R29: Start runs another project: the account shown stays that project's
  });
}
// paintSpawnAccount: the account select for src (the project the form's values are for, spawnSyncValues), else the picked profile.
function paintSpawnAccount(prefillAccount, src) {
  const row = $("spawn-account-row"), sel = $("spawn-account");
  if (globalThis.spawnResume) {
    spawnResumeAccount();
    syncSpawnPreview();
    paintSpawnAcctHint();
    return;
  }
  const prof = src || currentProfile();
  const pick = acctSpawnPick(prefillAccount, prof && prof.account);
  const names = acctChoices(accountsCache, pick);
  if (!prof || !prof.claude || names.length < 2) {
    row.hidden = true;
    sel.replaceChildren();
    paintSpawnAcctHint(); // one account only: the hint can still say `default` has no login, with Settings as the way out
    renderSpawnReach();
    return;
  }
  const lims = acctLimitsMap(lastRateLimits);
  const now = Math.floor(Date.now() / 1000);
  sel.replaceChildren(...names.map((n) => {
    const o = document.createElement("option");
    o.value = n;
    o.textContent = acctOptionLabel(n, lims[n], now);
    return o;
  }));
  sel.value = pick;
  row.hidden = false;
  syncSpawnPreview(); // the reach box's Account row reads the picked account
  paintSpawnAcctHint();
}

// spawnSyncValues: R29 (#414). The form's account and option controls show the saved values of the project Start runs: the planned
// project when Start uses or converts another project than the one picked (tierPlannedProfile, the start line names it), else the
// picked one. When that project changes they are drawn again from it, as picking it in the form would draw them (renderOptions, its
// remembered choices, its account), and the request sends what they show: another project never runs under the Template's account
// or a less strict mode, and Start's remember never stores the Template's account under it. A control the user changed in this
// dialog keeps the user's value: it is this run's own choice. Called by tierStartLine each time it draws the line, by spawnNeedsCopy
// once Start has its project, and after the paths that draw the picked profile's values (again: redraw a planned project's values
// even when they were drawn before, since those paths painted the picked profile's account over them).
// C4: when the project changes (not a redraw of the same one), what the user touched goes through the remember widening rule against
// that project (spawnTouchedPlan): a touched value that would widen its own settings falls back to its saved value, and the carry
// note names it. A redraw of the same project keeps every touched value: those are choices made for it.
function spawnSyncValues(again) {
  if (globalThis.spawnResume) return; // it runs its own project, with the account of the conversation
  const planned = tierPlannedProfile();
  const src = planned ? planned.profile : currentProfile();
  if (!src || (src.name === spawnValuesOf && !(again === true && planned))) return;
  const moved = src.name !== spawnValuesOf;
  const root = $("spawn");
  const touched = {};
  // An open Other... with an empty or invalid field has no value to keep (optCtrlValue says ""), so it is kept as it stands.
  const open = optCustomOpenState(root);
  for (const ctrl of Array.from(root.querySelectorAll("[data-key]"))) if (ctrl.dataset.touched === "1" && !Object.prototype.hasOwnProperty.call(open, ctrl.dataset.key)) touched[ctrl.dataset.key] = optCtrlValue(ctrl);
  let acct = spawnAcctTouched && !$("spawn-account-row").hidden ? $("spawn-account").value : undefined;
  const plan = moved ? spawnTouchedPlan(touched, acct, src, accountsCache) : { options: touched, account: acct, dropped: [] };
  if (moved && acct !== undefined && plan.account === undefined) spawnAcctTouched = false; // dropped: the select shows the project's own
  acct = plan.account;
  const kept = new Map(Object.entries(plan.options));
  renderOptions(src);
  const carried = applySpawnCarry(src);
  for (const ctrl of Array.from(root.querySelectorAll("[data-key]"))) {
    if (!kept.has(ctrl.dataset.key)) continue;
    const v = kept.get(ctrl.dataset.key);
    if (ctrl.dataset.type === "bool") ctrl.checked = v === true;
    else if (ctrl.classList.contains("seg")) setSegValue(ctrl, String(v));
    else if (ctrl.dataset.custom === "1") optCustomSet(ctrl, v);
    else ctrl.value = String(v);
    ctrl.dataset.touched = "1";
  }
  for (const ctrl of Array.from(root.querySelectorAll('[data-custom="1"]'))) {
    if (!Object.prototype.hasOwnProperty.call(open, ctrl.dataset.key)) continue;
    optCustomSet(ctrl, open[ctrl.dataset.key], true);
    ctrl.dataset.touched = "1";
  }
  if (moved) spawnTouchedNoteSet(spawnTouchedNote(src.name, plan.dropped));
  paintSpawnAccount(acct !== undefined ? acct : carried, src);
  syncSpawnExtras(false);
}

// spawnTouchedNoteText: the line spawnSyncValues last put in the carry note for touched values it dropped (C4), "" for none.
let spawnTouchedNoteText = "";
// spawnTouchedNoteSet: the carry note says what the remembered choices (applySpawnCarry, just before) and the touched values dropped,
// in that order. With nothing dropped, an earlier touched line is taken out and anything else in the note stays.
function spawnTouchedNoteSet(text) {
  const el = $("spawn-carry-note");
  if (!el) return;
  let base = el.hidden ? "" : String(el.textContent || "");
  if (spawnTouchedNoteText && base.endsWith(spawnTouchedNoteText)) base = base.slice(0, base.length - spawnTouchedNoteText.length).trim();
  spawnTouchedNoteText = text;
  if (!text && base === (el.hidden ? "" : el.textContent)) return;
  spawnCarryNoteSet([base, text].filter(Boolean).join(" "), el.classList.contains("is-share") && !text);
}

// spawnAcctPasteClose: empties and hides the token paste host. A half-typed token is only ever in that form's password field, so
// this is what makes sure it never outlives the line (paintSpawnAcctHint) or the dialog (openSpawnDialog).
function spawnAcctPasteClose() {
  const paste = $("spawn-acct-paste");
  if (!paste) return;
  paste.replaceChildren();
  paste.hidden = true;
}

// The shared-path line (#410): a clone_share path the repo already tracks is in the copy anyway, so the line says so and offers to stop
// sharing it. spawnShareCache holds the tracked-shares answers by spawnShareKey (cleared when the dialog opens, so a repo that changed
// is asked again); spawnShareFlight the keys being asked; spawnShareBusy the key of a Stop in flight; spawnShareMsg what a refused Stop said.
// spawnShareAborts holds the reads in flight: a reset aborts them, so a reopen does not leave host git running for the last open.
const spawnShareCache = new Map();
const spawnShareFlight = new Set();
const spawnShareAborts = new Set();
let spawnShareBusy = "";
let spawnShareMsg = null;
let spawnShareGen = 0; // bumped by a reset: an answer asked before it is dropped
function spawnShareReset() {
  spawnShareGen++;
  spawnShareCache.clear();
  spawnShareFlight.clear();
  for (const c of spawnShareAborts) c.abort();
  spawnShareAborts.clear();
  spawnShareMsg = null;
}
// spawnShareKey: what the answer is about: the project, its repo and its shared paths (an edit to any of them asks again).
function spawnShareKey(p) {
  return p.name + "\n" + (p.clone_of || "") + "\n" + (Array.isArray(p.clone_share) ? p.clone_share : []).join("\n");
}
// spawnShareIsClone: whether the clone card is the one on screen, for this project's own copy. The desktop reads the cards, and not a
// clone card that converts (the folder is another repo: Start makes, uses or converts a project for that one, tierConvertNow); the phone
// has no cards, so it reads its Box/Host seg and the card the project and folder point at (the same pre-selection as the desktop's).
function spawnShareIsClone(prof) {
  if (drawerDesktop()) {
    const t = $("tierpick");
    return !!t && t.dataset.value === "clone" && !tierConvertNow();
  }
  return spawnWhere().runtime === "box" && tierPreselect({ profile: prof, cwd: getCwd(), home: window.HOME_DIR || "" }) === "clone";
}
async function spawnShareFetch(name, key) {
  if (spawnShareFlight.has(key)) return;
  const gen = spawnShareGen;
  spawnShareFlight.add(key);
  const ctl = new AbortController();
  spawnShareAborts.add(ctl);
  let tracked = [];
  try {
    const got = await api("/api/clone/tracked-shares?profile=" + encodeURIComponent(name), { signal: ctl.signal });
    if (got && Array.isArray(got.tracked)) tracked = got.tracked;
  } catch (_) { /* no clone, an older server, an error, an abort: no line */ }
  spawnShareAborts.delete(ctl);
  if (gen !== spawnShareGen) return; // the dialog was reopened meanwhile: this answer is of the last open
  spawnShareFlight.delete(key);
  spawnShareCache.set(key, tracked);
  const cur = currentProfile();
  if (cur && spawnShareKey(cur) === key) paintSpawnShareHint();
}
function paintSpawnShareHint() {
  const el = $("spawn-share-hint");
  if (!el) return;
  const prof = currentProfile();
  const hide = () => { el.replaceChildren(); el.hidden = true; };
  if (!prof || !Array.isArray(prof.clone_share) || prof.clone_share.length === 0 || !spawnShareIsClone(prof)) return hide();
  const key = spawnShareKey(prof);
  if (!spawnShareCache.has(key)) spawnShareFetch(prof.name, key);
  const h = spawnShareHint({ profile: prof, isClone: true, tracked: spawnShareCache.has(key) ? spawnShareCache.get(key) : null });
  if (h === null) return hide();
  el.replaceChildren();
  el.hidden = false;
  const said = document.createElement("span");
  if (spawnShareMsg && spawnShareMsg.key === key) said.textContent = spawnShareMsg.text;
  else {
    h.paths.forEach((path, i) => {
      const code = document.createElement("code");
      code.textContent = path;
      said.append(code);
      if (i < h.paths.length - 1) said.append(document.createTextNode(", "));
    });
    said.append(document.createTextNode(h.text));
  }
  const b = document.createElement("button");
  b.type = "button";
  b.textContent = h.label;
  if (h.action === "open") {
    b.className = "link";
    b.onclick = () => spawnShareOpenProject(prof.name);
  } else {
    b.className = "btn btn-sm";
    b.disabled = spawnShareBusy !== ""; // one Stop at a time, whichever project it is for
    b.onclick = () => spawnShareStop(prof.name, h.paths, key);
  }
  el.append(said, b);
}
// spawnShareStop: take the paths out of the project's clone_share (the profile page's own save: read it, change that one list, PUT it at
// the revision read). A refusal says why on the line and keeps the button. A save: the in-memory project loses the paths at once, the list
// is read again, and the lines that follow the project (this one, "What it gets") are drawn again; the form's other values stay as they are.
async function spawnShareStop(name, paths, key) {
  if (spawnShareBusy) return;
  spawnShareBusy = key;
  spawnShareMsg = null;
  paintSpawnShareHint();
  const path = "/api/profiles/" + encodeURIComponent(name);
  let saved = false;
  try {
    const doc = await api(path);
    const body = shareRemoveBody(doc, paths);
    await cdSendProfile(path, "PUT", withSchema(withRev(body, doc), pfSchema.get()));
    saved = true;
  } catch (e) {
    spawnShareMsg = { key, text: staleSave(e) ? name + " changed meanwhile. Try again." : (e && e.message) || "Something went wrong" };
  }
  spawnShareBusy = "";
  if (saved) {
    const row = profiles.find((p) => p.name === name);
    if (row) {
      const next = shareRemoveBody(row, paths);
      if ("clone_share" in next) row.clone_share = next.clone_share;
      else delete row.clone_share;
    }
    // The saved list is a new key: seed it with what is known (the old answer minus the removed paths), so the line does not go and ask again.
    const old = spawnShareCache.get(key);
    spawnShareCache.delete(key);
    if (row && Array.isArray(old)) spawnShareCache.set(spawnShareKey(row), old.filter((t) => !(t && paths.includes(t.path))));
    await refreshProfilesQuiet();
    syncSpawnPreview(); // "What it gets" follows the saved project
  }
  paintSpawnAcctHint(); // draws the shared-path line too
}
// spawnShareOpenProject: a project that cannot be edited here is read on its page; the dialog closes (no draft is kept: a draft would
// come back at the next plain New session).
async function spawnShareOpenProject(name) {
  closeDialog("spawn-modal");
  openSettings("manage");
  if (typeof pfvOnPage === "function" && pfvOnPage()) await pfvSwitch(name);
  else await editProfile(name);
}

// paintSpawnAcctHint: the hint under the account row (spawnAcctHint decides it): the store is locked, or the account a box would use
// has no Claude token. Desktop only but for the Combine line, and drawn from what the dialog shows now: the account the select holds (else the profile's own)
// and the card picked. It does nothing for the account it is about once `Use: <name>` switches it. The no-token line can open the
// token paste in #spawn-acct-paste; that form is left alone by a repaint that still draws the line for the same account and project
// (the accounts fetch landing, Use pressed for no change) and goes otherwise, so a token is never saved for an earlier choice.
function paintSpawnAcctHint() {
  paintSpawnShareHint(); // every place that repaints this line repaints the shared-path line (#410), on the phone too
  const el = $("spawn-acct-hint");
  if (!el) return;
  const paste = $("spawn-acct-paste");
  const closePaste = spawnAcctPasteClose;
  const prof = currentProfile() || {};
  const chosen = $("spawn-account-row").hidden ? (prof.account || "default") : ($("spawn-account").value || "default");
  const want = spawnAcctHint({ profile: prof, chosen, accounts: accountsCache, where: spawnWhere() });
  const h = drawerDesktop() || (want && want.kind === "combine") ? want : null;
  el.replaceChildren();
  el.hidden = h === null;
  el.classList.toggle("is-combine", !!h && h.kind === "combine"); // phone.css shows the line by it
  const forWhom = JSON.stringify([prof.name, chosen]);
  if (h === null || h.kind !== "nologin" || (paste && !paste.hidden && paste.dataset.openedFor !== forWhom)) closePaste();
  if (h === null) return;
  const link = (text, fn) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "link";
    b.textContent = text;
    b.onclick = fn;
    return b;
  };
  if (h.kind === "locked") {
    const t = document.createElement("span");
    t.textContent = h.text;
    el.append(t, link("Unlock", () => showSpawnUnlock(h.text, { retry: false })));
    return;
  }
  if (h.kind === "combine") {
    const t = document.createElement("span");
    t.textContent = h.text;
    el.append(t, link("Fix", () => { closeDialog("spawn-modal"); acctOpenRow(h.account); }));
    return;
  }
  // The account and the sentence are ONE flex item (the line is a wrapping flex row), so the name does not sit alone on its own line.
  const code = document.createElement("code");
  code.textContent = h.account;
  const said = document.createElement("span");
  said.append(code, document.createTextNode(" has no Claude token for boxes. A box will ask you to log in, and that login stays only in that box."));
  el.append(said);
  const btn = (text, fn) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn btn-sm";
    b.textContent = text;
    b.onclick = fn;
    return b;
  };
  // A past conversation keeps its account: no other is offered, and the token goes on that one.
  const tied = !!globalThis.spawnResume;
  for (const name of tied ? [] : h.uses) {
    el.append(btn("Use: " + name, () => {
      $("spawn-account").value = name;
      syncSpawnPreview();
      paintSpawnAcctHint();
    }));
  }
  if (!paste) return;
  // The component picks the account the token goes on (boxLoginTarget); no rememberFor, because Start remembers the account (below).
  // Saved: fetch the accounts and repaint the select on the new account, which ends this line and so closes the form.
  el.append(btn("Paste a setup-token", () => {
    if (!paste.hidden) return; // already open: a second click must not wipe what was typed
    paste.hidden = false;
    paste.dataset.openedFor = forWhom;
    boxLoginMount(paste, {
      [tied ? "account" : "forAccount"]: h.account,
      onSaved: async (name) => { await fetchAccounts(); paintSpawnAccount(name); },
      onCancel: closePaste,
    });
  }));
}

// syncSpawnExtras shows the first-message field and the replies toggle only
// for a profile whose agent takes them, and keeps the bypass warning honest.
// resetReplies re-reads the toggle from the profile's default (dialog open,
// profile change); an option/checkbox change keeps what the operator set.
// openSpawnDialog sets #agent programmatically, which fires no change event,
// so it calls this itself (memory profile-default-cwd-built).
function syncSpawnExtras(resetReplies) {
  const p = currentProfile();
  $("spawn-prompt-row").hidden = !promptFieldVisible(p) || !!globalThis.spawnResume;
  $("spawn-replies-row").hidden = !repliesFieldVisible(p);
  if (resetReplies) $("spawn-replyable").checked = spawnResumeReplies(p);
  $("spawn-bypass-warn").hidden = !bypassWarningShown(p, dialogOptions(), $("spawn-replyable").checked);
  syncCritRmRow();
  if (typeof syncSpawnGate === "function") syncSpawnGate(); // a value put on the controls (carry, duplicate) may hold Start
}

// applySpawnPrefill fills the dialog from a session (Duplicate): cwd, tier and
// this run's option values, over the profile defaults openSpawnDialog set. Or from the share draft (pf.draft).
function applySpawnPrefill(pf) {
  if (pf.cwd) setSpawnCwd(pf.cwd);
  // A share draft (#387) is the user's own form back: the name and first message too, which a Duplicate never carries. Values only.
  if (pf.draft === true) {
    $("sess-name").value = pf.name || "";
    $("spawn-prompt").value = pf.prompt || "";
    if (pf.shared === true) spawnCarryNoteSet(spawnShareNote($("spawn-carry-note").textContent), true);
  }
  const seg = $("runtime-seg");
  if (pf.runtime && boxRuntime && seg) {
    setSegValue(seg, pf.runtime);
    tierApplyRuntime(pf.runtime, pf.clone); // a duplicate keeps its card (the open's profile reset ran before this)
  }
  for (const ctrl of $("spawn").querySelectorAll("[data-key]")) {
    const k = ctrl.dataset.key;
    if (!Object.prototype.hasOwnProperty.call(pf.options, k)) continue;
    const v = pf.options[k];
    if (ctrl.dataset.type === "bool") ctrl.checked = v === true;
    else if (ctrl.classList.contains("seg")) setSegValue(ctrl, ctrl.dataset.legacy === "1" && v === "" ? BYPASS_MODE : String(v)); // a legacy session recorded "": it ran as Bypass
    else if (ctrl.dataset.custom === "1") optCustomSet(ctrl, v);
    else ctrl.value = String(v);
  }
  updateRuntimeWarning();
  syncSpawnExtras(false);
}

// spawnCarryNoteSet writes the line under the form about what the last start had that this one does not carry; "" hides it.
// `top` (the line after a share's Apply, #387) draws it first in the form, where it is seen without scrolling.
function spawnCarryNoteSet(text, top) {
  const el = $("spawn-carry-note");
  if (!el) return;
  el.classList.toggle("is-share", top === true);
  el.textContent = text;
  el.hidden = text === "";
}

// applySpawnCarry opens the form on this profile's last model, effort and account (U2), after renderOptions has drawn the
// profile's own defaults. src: the project the values are for (spawnSyncValues), else the one picked.
// Desktop only; the phone returns undefined and touches nothing. spawnCarryPlan never lets a choice
// through that gives the agent more than the profile does: those are named in the note instead. The tier, the workspace, the
// replies box and the first message are never read from the store. Returns the account to start the select on.
function applySpawnCarry(src) {
  if (!drawerDesktop()) return undefined;
  const p = src || currentProfile();
  if (globalThis.spawnResume) { // its values are the server's, never the last start's
    spawnCarryNoteSet(spawnResumeNote(p));
    return undefined;
  }
  let raw = null;
  try { raw = localStorage.getItem(SPAWN_CHOICES_KEY); } catch (_) {}
  const store = spawnChoicesRead(raw);
  // Own property only: a profile named like an Object.prototype key has no entry.
  if (!p || !Object.prototype.hasOwnProperty.call(store.profiles, p.name)) { spawnCarryNoteSet(""); return undefined; }
  const plan = spawnCarryPlan(store.profiles[p.name], p, accountsCache);
  for (const ctrl of $("spawn").querySelectorAll("[data-key]")) {
    const k = ctrl.dataset.key;
    if (!Object.prototype.hasOwnProperty.call(plan.options, k)) continue;
    const v = plan.options[k];
    if (ctrl.dataset.type === "bool") ctrl.checked = v === true;
    else if (ctrl.classList.contains("seg")) setSegValue(ctrl, String(v));
    else if (ctrl.dataset.custom === "1") optCustomSet(ctrl, v);
    else ctrl.value = String(v);
  }
  spawnCarryNoteSet(spawnCarryNote(plan.dropped));
  syncSpawnExtras(false);
  return plan.account;
}

// spawnPromptDraft keeps a first message whose spawn failed, so reopening the
// dialog does not make the operator retype it. A form opened with a saved prompt (openSpawnDialog's {prompt}) does not take it: it can
// fail while an older message is kept.
let spawnPromptDraft = "";
const spawnPromptOlder = []; // the ones under it, the newest last: a plain open takes one at a time
let spawnPromptSaved = null; // the saved prompt this form opened with, as its field held it; null for every other open

// spawnPromptKeep: keep this first message; true when it is the one the next plain open shows. A saved prompt nobody changed is still in
// its list, so it never takes the place of an older message; anything else goes on top of it.
function spawnPromptKeep(text) {
  if (spawnPromptDraft.trim() !== "" && text !== spawnPromptDraft) {
    if (text === spawnPromptSaved || text.trim() === "") return false;
    spawnPromptOlder.push(spawnPromptDraft);
  }
  spawnPromptDraft = text;
  return true;
}
function spawnPromptTake() {
  const text = spawnPromptDraft;
  spawnPromptDraft = spawnPromptOlder.pop() || "";
  return text;
}

// The share draft (#387): "Share this folder…" (the refusal's button and the line under the Workspace field's) saves the form
// here, because the detour through Settings > VM folders and the Apply's restart takes minutes. The pure half is spawnform.js's
// (spawnShareDraftBuild / Parse / Prefill); this half reads the form and sessionStorage, and storage can be off (then nothing is
// kept and the dialog opens as it always did).
function spawnShareDraftSave() {
  if (globalThis.spawnResume) return; // a draft comes back as a plain New session, which would start something else
  try {
    const d = spawnShareDraftBuild({ agent: $("agent").value, cwd: getCwd(), name: $("sess-name").value, prompt: $("spawn-prompt").value, tier: tierPicked }, Date.now());
    sessionStorage.setItem(SPAWN_SHARE_DRAFT_KEY, JSON.stringify(d));
  } catch (_) { /* storage off or full: no draft */ }
}

// spawnShareDraftTake: the fresh draft, or null. It is removed as it is read (a stale one too), so one draft opens the dialog once.
function spawnShareDraftTake() {
  let raw = null;
  try {
    raw = sessionStorage.getItem(SPAWN_SHARE_DRAFT_KEY);
    if (raw !== null) sessionStorage.removeItem(SPAWN_SHARE_DRAFT_KEY);
  } catch (_) { return null; }
  return raw === null ? null : spawnShareDraftParse(raw, Date.now());
}

// spawnShareApplyDone: the VM folder Apply moved from running to done (vmapply.js, vmaChanged). With a fresh draft, New session
// opens filled in, nothing submitted: openSpawnDialog fills the dialog in place when it is already open. A failed Apply keeps the
// draft (the next successful Apply, or the next plain New session, restores it). An open or a start already in flight, or a past
// conversation in the form, leaves it where it is:
// a start's success would clear the form, and the draft with it.
function spawnShareApplyDone(prev, job) {
  if (!prev || prev.state !== "running" || !job || job.state !== "done" || spawnOpening || spawnBusy || globalThis.spawnResume) return;
  const d = spawnShareDraftTake();
  if (!d) return;
  openSpawnDialog(d.agent, spawnShareDraftPrefill(d, true, tierWhere(d.tier)));
}

// updateSpawnBoxOwned: under the Workspace field, before submit, when a host-tier session is pointed at a box's
// private copy (a folder a clone-mode profile's box writes in): the server refuses it (box.ErrBoxOwned) and that
// stays; this says why and which folder to use instead. Same field and tier as the refusal, on desktop and phone.
function updateSpawnBoxOwned() {
  const el = $("spawn-ws-owned");
  if (!el) return;
  const host = (metaLoaded && !boxRuntime) || spawnWhere().runtime === "host";
  const hit = spawnBoxOwnedHit(getCwd(), host ? "host" : "box", profiles);
  el.textContent = hit ? spawnBoxOwnedLine(hit, !!globalThis.spawnResume) : "";
  el.hidden = !hit;
}

// updateRuntimeWarning: #runtime-warn says one thing now, and only on the box tier: the picked workspace itself cannot be the
// box's one writable mount (home, an ancestor of home, or "/"). The old <select> simply disabled these entries so this state was
// unreachable; the free-text field can no longer prevent typing/picking one, so this is the reactive replacement, named after the
// fact, not blocked. Host has no sentence here any more: the Host card and the phone's lines say what Host is (spec §7, §12).
// Advisory only: the actual gate is the server's own refusal (box.ErrUnboxableWorkspace, surfaced by handleSessions in api.go),
// which still runs regardless of what this function decides to show.
function updateRuntimeWarning() {
  syncSpawnPreview(); // tier or workspace changed: the desktop reach box follows
  updateTierExplain(); // the phone's box line names a copy only while the seg is on Box
  syncSpawnVMFilter(); // a box lists only shared folders; a host session lists them all
  updateSpawnBoxOwned();
  paintSpawnWsCheck(); // the line follows the tier and the clone card
  paintRuntimeWarn();
}

// spawnShareLink: "Share this folder…" for New session's own lines (vmfolders.js vmShareLinkFor, a Mac only): the form is kept and
// New session closes first, as the start refusal's button does (#387), then Settings > VM folders opens: with the add card filled in
// for a path, or only the list for "" (a folder already listed, #424 host review).
function spawnShareLink(path) {
  const link = vmShareLinkFor(path, path ? "rw" : "", "spawn"); // no path: the list only (vmShareLinkFor)
  if (!link) return null;
  const go = link.onclick;
  link.onclick = (e) => { spawnShareDraftSave(); closeDialog("spawn-modal"); go(e); };
  return link;
}

// paintRuntimeWarn: #runtime-warn itself. Also repainted when the workspace check answers (setSpawnWsCheck), because a folder the
// box VM cannot see is known from that answer's machine-readable code (box.code "not_shared"), never from the reason's English:
// then the warning says it in vmfolders.js's words and offers Share this folder… (#424). Any other reason stays the server's, and so
// does a folder shared read-only (code "not_shared" with vm_shared true, as the desktop's wsCheckLine reads it): the user listed it
// read-only, and a Share link would open an add card that switches it to read & write with no note (#424 host review). vm_shared is
// false for a folder listed and not applied yet too; vm_pending tells that one apart, and its link opens the list only.
function paintRuntimeWarn() {
  const seg = $("runtime-seg"), warn = $("runtime-warn");
  if (!seg || !warn) return;
  // The desktop says it once, under Folder (paintSpawnWsCheck draws spawnLocalRefusal's reason there). This box is the phone's.
  const own = drawerDesktop() ? null : spawnLocalRefusal();
  if (!own) {
    warn.hidden = true;
    return;
  }
  // The check is of this folder (its answer for another one is not this warning's), and says the box VM cannot see it.
  const chk = spawnWsCheck;
  const unseen = !!chk && chk.path === getCwd() && !!chk.box && chk.box.code === "not_shared";
  if (unseen && chk.vm_shared === false) {
    // A folder listed and not applied yet (vm_pending) says so, and its link opens the list: its fix is Apply (#424 host review).
    const pending = chk.vm_pending === true;
    warn.textContent = "⚠ " + spawnVMWords(own.label, pending ? "pending" : "not_shared") + SPAWN_NOT_SHARED_TAIL + " Pick a project root, or choose host deliberately.";
    const link = spawnShareLink(pending ? "" : chk.add_root_path || chk.path);
    if (link) warn.append(link);
  } else {
    warn.textContent = "⚠ " + own.label + " cannot be boxed — " + own.reason + ". Pick a project root, or choose host deliberately.";
  }
  warn.hidden = false;
}

// spawnLocalRefusal: the page's own answer to "can a box take the folder in the field", without the server's check: {reason, label}, or
// null when it can, on Host, or (desktop) with no box layer: the hidden seg holds nothing then, so this would blame a folder for a
// tier no session is on, and the boxes-unavailable line (syncSpawnGate) says what is true (#142).
function spawnLocalRefusal() {
  if (drawerDesktop() && metaLoaded && !boxRuntime) return null;
  if (spawnWhere().runtime === "host") return null;
  const cwd = getCwd();
  if (!cwd) return null;
  // A cwd matching one of the depth-1 entries /api/workspaces enumerates
  // already carries the server's own boxable/reason (see workspaceOptions) —
  // prefer that over the heuristic, which knows nothing about, say, a
  // symlinked child of home the server resolved differently.
  const known = workspacesCache.find((w) => w.path === cwd);
  const reason = known ? (!known.boxable && known.reason) : unboxableCwdReason(cwd, window.HOME_DIR || "");
  return reason ? { reason, label: known ? known.label : shortPath(cwd) } : null;
}

// openSpawnDialog preselects whatever the one-click button would have done, so
// "Advanced…" elaborates the visible target instead of presenting a fresh form.
// prefill (Duplicate, see spawnPrefill) is applied last, over those defaults —
// only when its profile still exists.
// It refetches profiles first: the form sends runtime/options/account/replyable
// from profiles[], and the request value overrides the server's profile, so a
// stale copy would silently revert an edit made from another tab. A failed
// refresh still opens (the old copy is usable) but says so.
// A second open while the first awaits the refetch would run the body twice, and
// the second pass would re-apply profile defaults over what was typed meanwhile.
let spawnOpening = false;
// refreshBoxMeta re-reads the box fields of /api/meta, as the dialog opens and before a daemon-down block refuses a Spawn. A box profile's
// Spawn is blocked from them (#142), so a page loaded while Docker was down must not keep blocking after the server has re-checked it
// (box_daemon_reason clears within seconds). Only the box fields, and only once the page's own first read has landed (initEnv sets the
// rest of the meta). A failed or slow read keeps what the page has.
async function refreshBoxMeta() {
  if (!metaLoaded) return;
  try {
    const meta = await api("/api/meta", { signal: deadlineSignal(5000) });
    if (!meta || typeof meta !== "object") return;
    applyBoxMeta(meta);
  } catch (_) { /* the values the page already holds */ }
}
// prefill.resume ({place, id, title, reason, form}): the dialog continues a past conversation (spawnresume.js). false when it did not
// open for it: the phone has no such form, and a start under way still reads and writes the controls.
// prefill.prompt (a string): the dialog opens with this saved prompt as its first message (savedspawn.js), otherwise as a plain New
// session of that project. A kept first message stays kept. false when it did not open: as for a resume, or the dialog is open already
// and may hold a message being written.
async function openSpawnDialog(preselectAgent, prefill) {
  const resume = (prefill && prefill.resume) || null;
  // A share draft carries its own message, with the rest of its form.
  const prompt = prefill && prefill.draft !== true && typeof prefill.prompt === "string" ? prefill.prompt : null;
  if ((resume || prompt !== null) && (spawnOpening || spawnBusy || !drawerDesktop())) return false;
  if (prompt !== null && $("spawn-modal").open) return false;
  if (spawnOpening) return;
  spawnOpening = true;
  let fresh;
  try {
    // In parallel, so the phone's open is not slowed by a read it does not use.
    const metaRead = refreshBoxMeta();
    fresh = await loadProfiles(false);
    await metaRead;
  } finally {
    spawnOpening = false;
  }
  if ((resume || prompt !== null) && (spawnBusy || !drawerDesktop())) return false; // either may have changed while the projects were read
  if (globalThis.spawnResume) spawnResumeEnd(); // its close event may still be queued
  if (resume) spawnResumeBegin(resume);
  spawnAcctPasteClose(); // an unsaved token never survives close and reopen: the paste form starts empty and hidden
  spawnShareReset(); // the repo may have changed since the last open
  spawnCarryNoteSet(""); // the phone never writes it otherwise: a note from the last open must not stay
  // A plain New session open (no profile asked for, nothing to duplicate) takes the draft a share left behind and not yet restored
  // (an Apply that failed or did not finish): the same restore as after Apply, without its "Folder shared" line (#387).
  if (!preselectAgent && !prefill) {
    const draft = spawnShareDraftTake();
    if (draft) {
      preselectAgent = draft.agent;
      prefill = spawnShareDraftPrefill(draft, false, tierWhere(draft.tier));
    }
  }
  const last = loadLastSpawn();
  // An explicit profile (palette, Start, Duplicate, a workspace group's + with the
  // folder's profile) is honoured as asked; the default pick is the last used,
  // never the quick-shell profile.
  const want = preselectAgent && profiles.some((p) => p.name === preselectAgent)
    ? preselectAgent
    : pickSpawnProfile(profiles, last, window.shellProfile || "", loadSpawnTried());
  // A Duplicate's own values win where its prefill applies (same profile); everywhere else the profile's last model, effort and
  // account are put back over the profile's defaults.
  // A share draft is not a Duplicate: the remembered model, effort and account still apply under it.
  const prefillApplies = !!(prefill && prefill.agent && want === prefill.agent && prefill.draft !== true);
  let carried;
  spawnAcctTouched = false; // a fresh open: no account was picked in it yet
  if (resume) {
    renderOptions();
    applySpawnCarry();
  } else if (want) {
    $("agent").value = want;
    renderOptions();
    if (!prefillApplies) carried = applySpawnCarry();
  }
  if (prefillApplies) spawnCarryNoteSet("");
  // The seg's own list never changes here (only which button is active
  // might), but rebuilding against the just-set #agent.value is simplest and
  // cheap — a handful of DOM nodes, rebuilt on every dialog open already.
  renderProfileSeg();
  // Tier first: it decides which workspaces are boxable, for the warning below.
  syncRuntimeField();
  tierVmFetch(); // not awaited: the cards draw first and gain the VM line when it answers
  hideSpawnNotShared();
  loadSpawnVMFilter(); // not awaited: the picker reads the filter when it draws
  // A Duplicate's account applies only where its prefill does (same profile).
  syncSpawnAccount(prefillApplies ? prefill.account : carried);
  if (!resume) {
    // A share draft's own message goes in below, over what is in the field: the kept one stays kept then too.
    const drafted = prefill && prefill.draft === true && want === prefill.agent && !!prefill.prompt;
    $("spawn-prompt").value = prompt !== null ? prompt : drafted ? "" : spawnPromptTake();
    spawnPromptSaved = prompt !== null ? $("spawn-prompt").value : null;
  }
  syncSpawnExtras(true);
  // Fresh open: don't carry a stale pick across dialog sessions. In priority
  // order (spawnCwdChoice): the profile's default_cwd, the last spawn's directory
  // only when that spawn was of THIS profile (another profile's leftover is never
  // prefilled) and, on the desktop only, not a scratch folder under /tmp (the phone
  // keeps its prefill as it was), then the first workspace usable on the tier. A
  // last cwd that is unusable on this tier is still restored; the warning below
  // names why, so choosing box vs. host stays the user's call, not a silent discard.
  // The source rides along: the help line under the field names it.
  const choice = spawnCwdChoice({ profile: currentProfile(), last, workspaces: workspacesCache, tier: spawnWhere().runtime || "", skipScratch: drawerDesktop(), configCwd });
  setSpawnCwd(choice.cwd, choice.source); // no effect on a past conversation's folder
  if (prefill && !resume) {
    // A group's + names a workspace and no profile: that is not a profile gone missing, so no toast.
    // With no path either there is nothing to apply: the workspace spawnCwdChoice chose stays.
    if (!prefill.agent) {
      if (typeof prefill.cwd === "string" && prefill.cwd !== "") setSpawnCwd(prefill.cwd, prefill.source || "");
    } else if (want === prefill.agent) applySpawnPrefill(prefill);
    else showToast('"' + prefill.agent + '" no longer exists — pick one', { error: true });
  }
  onSpawnCwdChanged();
  if (spawnWsPicker) spawnWsPicker.showIdleNote();
  hideSpawnUnlock();
  spawnOptsReset(); // Change starts closed; the gate below opens it for a field that needs filling in
  spawnPlistResetSearch(); // a fresh open starts with an empty profile filter
  spawnMCPReset(); // and no left-out MCP answer or open confirm from the last open (#409)
  spawnPanelOpen();
  paintSpawnChrome();
  openDialog("spawn-modal");
  setDialogError("spawn-modal", fresh ? "" : "Could not refresh projects — showing the settings loaded earlier. Reopen to retry.");
  syncSpawnGate(); // the line was just reset: the phone's no-box reason goes back on it
  // The reopen after Apply comes unasked, maybe while the user types elsewhere: focus the note, never a field a stray Enter submits.
  if (prefill && prefill.shared === true) $("spawn-carry-note").focus();
  else spawnFocusOpen();
  spawnGateReveal(); // after the focus above, which may scroll the form back to its top
}

// --- desktop empty states (spec 5.9) -----------------------------------------
// What the pane area says when no pane has a tab: "none" (sessions exist; the
// recent profiles to start from) or "first" (a fresh install: three steps).
// Everything profile- or path-derived goes in through textContent.
function emptyStateInput() {
  return {
    // Unknown sessions (null) keep the model silent: a built-in-only user with
    // live sessions must not see the first-run screen while the poll is out.
    sessions: sessionsLoaded && bootRestoreDone ? lastSessions : null,
    profiles: profilesLoaded ? profiles : null,
    recent: readRecent(deskStorage()),
    // Nothing was ever started in this browser: with bare config profiles that is the first run right after `culibox init`.
    fresh: !loadLastSpawn() && readRecent(deskStorage()).length === 0,
    startTier: firstStartTier(),
    // The box Claude-token state for step 1: batch A's one rule over the account list and the WHOLE remembered-choices store, the
    // profile New session opens on. Desktop only (Welcome is never drawn on the phone). "" until the accounts have loaded.
    token: drawerDesktop() ? welcomeToken({ profile: firstStartProfile(), accounts: accountsCache, choices: spawnChoicesRead(welcomeChoicesRaw()) }) : "",
  };
}

// welcomeChoicesRaw: the remembered-choices store's raw text; storage can be off.
function welcomeChoicesRaw() {
  try { return localStorage.getItem(SPAWN_CHOICES_KEY); } catch (_) { return null; }
}

// firstStartProfile: the profile New session opens on (pickSpawnProfile's pick), or null before profiles load. The tier and the
// token line of Welcome step 1 both read this one pick.
function firstStartProfile() {
  if (!profilesLoaded || !Array.isArray(profiles)) return null;
  const name = pickSpawnProfile(profiles, loadLastSpawn(), window.shellProfile || "", loadSpawnTried());
  return profiles.find((x) => x.name === name) || null;
}

// firstStartTier: the tier New session opens on, for Welcome step 1: the effective runtime of that profile
// ("box" after init, "host" on a zero-config instance); "" before profiles load. One whose saved tier is not known opens on Box
// (tierPreselect).
function firstStartTier() {
  const p = firstStartProfile();
  if (p && p.saved_tier_unknown) return "box";
  return p && typeof p.runtime === "string" ? p.runtime : "";
}

function emptyEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function emptyKbd(text) { return emptyEl("span", "empst-kbd", text); }

function emptyHint() {
  const hint = emptyEl("div", "empst-hint");
  // One key cap per glyph on macOS (⇧ ⌘ K), per "+"-separated name elsewhere.
  const chord = shortcutHint("palette.open", IS_MAC);
  const pal = emptyEl("span");
  for (const k of IS_MAC ? Array.from(chord) : chord.split("+")) pal.append(emptyKbd(k), " ");
  pal.append("command palette");
  hint.append(pal, emptyEl("span", "", "All projects and templates in New session"));
  return hint;
}

// emptyHero: the 32 px muted glyph above a full-surface empty state's title, drawn for the declared kind (G4 90).
function emptyHero(kind) {
  const e = emptyState(kind);
  return uiIcon(e.icon, { size: 32, cls: "empty-glyph empty-hero" });
}

function emptyNoneEl(m) {
  const root = emptyEl("div", "placeholder empst");
  root.append(
    emptyHero("none"),
    emptyEl("h1", "empst-title", "No session open"),
    emptyEl("p", "empst-sub", "Pick a session on the left, or start an agent from a project you used recently."),
  );
  if (m.profiles.length) {
    const rows = emptyEl("div", "empst-rows");
    for (const name of m.profiles) {
      const p = profiles.find((x) => x.name === name);
      if (!p) continue;
      const row = emptyEl("div", "empst-row");
      const start = emptyEl("button", "btn", "Start session");
      start.type = "button";
      start.onclick = () => openSpawnDialog(name);
      // What the profile reaches, in the words of the New session list (one function draws both).
      row.append(emptyEl("b", "empst-name", name), start, emptyEl("small", "empst-touch", profileTouchLine(p, metaLoaded ? boxRuntime : undefined)));
      rows.append(row);
    }
    root.append(rows);
  }
  root.append(emptyHint());
  return root;
}

// welcomeTokenOpen: batch A's paste component is mounted in Welcome step 1 (C-L5). Welcome is rebuilt wholesale on any key change,
// which would wipe a half-typed token or store passphrase, so refreshEmptyState holds while it is set. onSaved/onCancel clear it
// before they repaint; desktopEmptyState clears it too, since a fresh Welcome node has no component in it.
let welcomeTokenOpen = false;
// The node and the host element the component is mounted in, and whether its mount is still in flight (the store-details read is
// awaited before anything is drawn). welcomeHeld() is the one question every repaint asks: the hold is real only while the component
// can take input (a field in the host) or is still being drawn. A component that finished with no field (the store details could
// not be read: just an error line) protects nothing, so the hold is simply not in force and "Paste a setup-token" works again (and it is back as soon as a field appears).
let welcomeNode = null;
let welcomeForm = null;
let welcomeFormMounting = false;
function welcomeHeld() {
  // Read-only on purpose: the component re-mounts into the same host after the store is made (macOS: one button and no field first,
  // then the paste field), so "no field now" must not end the hold for good. Only close and desktopEmptyState clear the flag.
  return welcomeTokenOpen && (welcomeFormMounting || !!(welcomeForm && welcomeForm.querySelector("input")));
}

function emptyLink(label, run) {
  const b = emptyEl("button", "link", label);
  b.type = "button";
  b.onclick = run;
  return b;
}

function emptyFirstEl(m) {
  const root = emptyEl("div", "placeholder empst empst-first");
  root.append(
    emptyHero("first"),
    emptyEl("h1", "empst-title", "Welcome to CuliBox"),
    emptyEl("p", "empst-sub", "Run AI agents, keep them contained, and let them touch your cloud safely. Three steps:"),
  );
  const desktop = drawerDesktop();
  const dk = emptyFirstDocker({ metaLoaded, boxRuntime, reason: boxUnavailableReason, daemon: boxDaemonReason, next: boxNextStep, installUrl: boxInstallUrl });
  // btn is null for step 2: Docker has no button here, only the state and what to do about it (founder F3).
  const step = (n, title, desc, btn) => {
    const el = emptyEl("div", "empst-step");
    el.append(emptyEl("span", "empst-n", String(n)), emptyEl("b", "empst-t", title));
    if (btn) el.append(btn);
    el.append(emptyEl("small", "empst-d", desc));
    return el;
  };
  const button = (label, cls, run) => {
    const btn = emptyEl("button", cls, label);
    btn.type = "button";
    btn.onclick = run;
    return btn;
  };
  const tier = m && m.startTier;
  // Desk (#397, spec 6.4): "Start at Desk" is step 1's primary and New session its secondary; without Desk, New session alone.
  const desk = typeof dkWelcome === "function" ? dkWelcome() : null;
  let starts = button("New session", "pbtn", () => openSpawnDialog());
  if (desk) {
    const go = button(desk.label, "pbtn", () => (desk.disabled ? showToast(desk.title, { error: true }) : deskClick()));
    go.title = desk.title;
    if (desk.disabled) go.setAttribute("aria-disabled", "true");
    starts = emptyEl("span", "empst-btns");
    starts.append(go, button("New session", "btn", () => openSpawnDialog()));
  }
  const step1 = step(1, "Start an agent", emptyFirstStartLine({ tier, metaLoaded, boxRuntime, daemonReason: boxDaemonReason, token: m && m.token }), starts);
  // Desktop only: the box Claude-token state and its action, from the one rule New session uses. Setup mounts batch A's paste
  // component in the host below the line, in place (no account: boxLoginTarget decides, remembered for the profile New session
  // opens on). Unlock is the sidebar's own passphrase field. Nothing is drawn until the accounts have loaded.
  const tl = desktop && tier === "box" ? emptyFirstTokenLine(m && m.token) : null;
  if (tl) {
    const tok = emptyEl("div", "empst-token");
    tok.append(emptyEl("span", "", tl.text));
    if (tl.action === "setup") {
      const form = emptyEl("div", "empst-token-form");
      // A stale form (its node was dropped, e.g. at phone width) must not clear the hold of a newer one.
      const close = () => { if (welcomeForm !== form) return; welcomeTokenOpen = false; welcomeFormMounting = false; form.replaceChildren(); refreshEmptyState(); };
      tok.append(emptyEl("span", "", " "), emptyLink(tl.label, () => {
        if (welcomeHeld()) return;
        welcomeTokenOpen = true;
        welcomeFormMounting = true;
        welcomeNode = root;
        welcomeForm = form;
        const p = firstStartProfile();
        Promise.resolve(boxLoginMount(form, { rememberFor: p ? p.name : "", forAccount: boxLoginNow(p).account, onSaved: close, onCancel: close }))
          .catch(() => {})
          .then(() => { if (welcomeForm === form) welcomeFormMounting = false; });
      }));
      step1.append(tok, form);
    } else {
      if (tl.action === "unlock") tok.append(emptyEl("span", "", " "), emptyLink(tl.label, () => storeFocusField()));
      step1.append(tok);
    }
  }
  const step2 = step(2, "Put it in a box", "A container that sees only its workspace. Needs " + dk.tool + dk.found + ".", null);
  // Desktop only (the phone never shows this node; the guard keeps it so). Metadata has answered: the server's plain reason (a text
  // node), its next step as it comes (backticks and all) and the install link when there is one. Each only when non-empty.
  if (desktop && (dk.why || dk.next || dk.link)) {
    const why = emptyEl("div", "empst-why");
    if (dk.why) why.append(emptyEl("span", "empst-reason", dk.why));
    if (dk.next) why.append(emptyEl("span", "empst-next", dk.next));
    if (dk.link) {
      const a = emptyEl("a", "link", dk.link.text);
      a.href = dk.link.href;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      why.append(a);
    }
    step2.append(why);
  }
  const steps = emptyEl("div", "empst-steps");
  steps.append(
    step1,
    step2,
    step(3, "Connect your cloud", "AWS SSO, or GitHub (an App or a token). Read-only by default; you choose where agents may write.", button("Add credentials", "btn", () => openSettings("creds"))),
  );
  const hint = emptyEl("div", "empst-hint");
  const lead = emptyEl("span", "", "Settings \u2192 ");
  lead.append(emptyLink("Projects", () => openSettings("manage")), emptyEl("span", "", " \u00b7 "), emptyLink("Credentials", () => openSettings("creds")));
  hint.append(lead, emptyEl("span", "", "\u00b7"), docsLinkEl("How CuliBox works", "README.md"));
  // The guides as they are on this machine, in Desk (written when Desk is made, refreshed at every Desk start).
  root.append(steps, hint);
  if (desk && desk.guides) root.append(emptyEl("p", "empst-guides", "Guides on this machine: " + desk.guides));
  return root;
}

// desktopEmptyState: the node renderGrid shows in place of the panes, or null
// (mobile, a pane has a tab, or nothing is known yet: the pane's own "Click a
// session" note then stands in).
function desktopEmptyState() {
  // The sidebar toggle, the steer rail, the layout picker and a resize all call renderGrid directly. While the paste component is
  // open in the Welcome node on screen, that same node is handed back (a rebuild would wipe the typed token or passphrase) and
  // the key it was drawn for is kept, so refreshEmptyState repaints when the component closes. Anything else drops the hold: a
  // node drawn now has no component in it, and leaving the desktop (no Welcome on the phone) drops the form with the node.
  const keep = welcomeHeld() ? welcomeNode : null;
  const keptKey = emptyShownKey;
  const keptMounting = welcomeFormMounting;
  emptyShownKey = "";
  welcomeShown = false;
  welcomeTokenOpen = false;
  welcomeFormMounting = false;
  welcomeNode = null;
  welcomeForm = null;
  if (!drawerDesktop() || cells.some((c) => c.tabs.length)) return null;
  const m = emptyStateModel(emptyStateInput());
  if (!m.kind) return null;
  if (keep && m.kind === "first") {
    welcomeTokenOpen = true;
    welcomeNode = keep;
    welcomeForm = keep.querySelector(".empst-token-form");
    welcomeFormMounting = keptMounting;
    welcomeShown = true;
    emptyShownKey = keptKey;
    return keep;
  }
  emptyShownKey = emptyStateKey(m);
  welcomeShown = m.kind === "first";
  // Welcome step 1 needs the account list; a page that never loaded it asks once and repaints when it answers.
  if (welcomeShown && !welcomeAccountsAsked && !(Array.isArray(accountsCache) && accountsCache.length)) {
    welcomeAccountsAsked = true;
    fetchAccounts().then(refreshEmptyState);
  }
  return m.kind === "first" ? emptyFirstEl(m) : emptyNoneEl(m);
}

// welcomeShown: the node on screen is Welcome (set by desktopEmptyState). welcomeAccountsAsked: the account list was asked for once
// for it. welcomeStoreUnlocked is called by store.js's refreshStore when the store goes from locked to unlocked (C-L6): the sidebar
// unlock re-reads neither /api/accounts (token_locked) nor /api/profiles (box_claude_credential), so Welcome would keep saying
// "saved, store locked". The same two reads New session's hint does.
let welcomeShown = false;
let welcomeAccountsAsked = false;
function welcomeStoreUnlocked() {
  if (!welcomeShown || !drawerDesktop()) return;
  Promise.all([fetchAccounts(), refreshProfilesQuiet()]).then(refreshEmptyState);
}

// The repaint key: what Welcome and the "none" screen say. Welcome's token state and the server's next step are in it, so
// either changing repaints the screen.
function emptyStateKey(m) {
  return JSON.stringify([m.kind, metaLoaded, !!boxRuntime, boxRuntime ? boxDaemonReason : boxUnavailableReason, m.profiles.map((n) => {
    const p = profiles.find((x) => x.name === n);
    return [n, p ? profileTouchLine(p, metaLoaded ? boxRuntime : undefined) : ""];
  }), m.startTier || "", m.token || "", boxNextStep, boxInstallUrl, typeof dkWelcome === "function" ? dkWelcome() : null]);
}

// refreshEmptyState: the poll, a profile load or the meta answer changed what
// the empty state should say; repaint only when it did.
function refreshEmptyState() {
  if (!drawerDesktop() || cells.some((c) => c.tabs.length)) return;
  if (welcomeHeld()) return; // C-L5: a repaint would wipe the open token form
  const m = emptyStateModel(emptyStateInput());
  const key = m.kind ? emptyStateKey(m) : "";
  if (key !== emptyShownKey) renderGrid();
}

// paintSpawnChrome: the parts of the New session dialog whose words, or order, depend on the layout. On the desktop the
// submit says "Start session" with its shortcut, the footer says why it is off (paintSpawnWhy), and the Name label's
// "(optional)" is muted; the phone keeps "Spawn ⏎", its text hint (app.css hides it) and its one text node. The
// desktop's label is built here, not in index.html, so the phone's markup stays what it was. Called when the dialog
// opens (the window may have changed size since boot), at boot, and when the window crosses the phone edge.
function paintSpawnChrome() {
  const desktop = drawerDesktop();
  spawnOptsPlace(desktop);
  const go = $("spawn").querySelector('button[type="submit"]');
  if (go && go.getAttribute("aria-busy") !== "true") spawnSubmitPaint(go, desktop); // a busy one says "Starting…"
  const foot = $("spawn-foot-hint");
  if (foot && !desktop) {
    foot.textContent = shortcutHint("spawn.submit", IS_MAC) + " to spawn";
    foot.title = "";
    if (go) go.removeAttribute("aria-describedby");
  }
  const name = document.querySelector('#spawn-name-row > label[for="sess-name"]');
  if (name) {
    if (desktop) {
      const opt = document.createElement("span");
      opt.className = "opt";
      opt.textContent = "(optional)";
      name.replaceChildren("Name ", opt);
    } else {
      name.textContent = "Name (optional)";
    }
  }
  syncSpawnGate(); // the footer's reason and the options line are the layout's too
}

function initSpawnControl() {
  // The .seg's own buildSeg onChange (wired in syncRuntimeField) already calls
  // updateRuntimeWarning on every click — a .seg is buttons, not a form
  // control, so there is no native "change" event to hook here.
  // openSpawnDialog awaits loadProfiles (up to 5s), so a slow open reads
  // "Opening…" on the button instead of looking dead. Both are persistent
  // buttons; the sidebar menu item has none, so it stays unwrapped.
  $("spawn-go").onclick = () => withPending($("spawn-go"), "Opening…", () => openSpawnDialog());
  // the sidebar top's button: the same flow as "+ new"
  $("side-new").onclick = () => withPending($("side-new"), "Opening…", () => openSpawnDialog());
  dkInit(); // the Desk buttons (#397): sidebar, phone, the notice; the rail, Welcome and the palette read it
  $("spawn-replyable").onchange = () => {
    if (globalThis.spawnResume) globalThis.spawnResume.replies = $("spawn-replyable").checked;
    syncSpawnExtras(false);
  };
  $("spawn-account").addEventListener("change", () => { spawnAcctTouched = true; syncSpawnPreview(); paintSpawnAcctHint(); });
  $("spawn-prompt-hint").textContent = shortcutHint("spawn.submit", IS_MAC) + " spawns";
  initSpawnOpts();
  paintSpawnChrome();
  // From any field of the form (it bubbles up from the first message, the name,
  // the selects), and from Start (spawnopts.js). The submit handler spawns only
  // when the workspace field shows the directory in use.
  $("spawn").addEventListener("keydown", spawnSubmitKey);
}

// spawnBusy: a spawn POST is in flight. The dialog now stays open until the
// server answers (a refused spawn must be able to show its unlock form in
// place), so a second submit would start a second session.
let spawnBusy = false;
// The Keychain refusal text the spawn dialog's error line is showing, if it is.
let spawnUnavailMsg = "";

// hideSpawnUnlock clears the inline unlock block. Called on every dialog open
// and on Retry, so a stale "store unlocked" never outlives its dialog.
function hideSpawnUnlock() {
  const box = $("spawn-unlock");
  if (!box) return;
  box.hidden = true;
  box.replaceChildren();
}

// showSpawnUnlock: a spawn was refused with 423 store_locked. The dialog stays
// open with the unlock form inline; after a 204 it offers Retry, which submits
// the same form again.
function showSpawnUnlock(message, opts) {
  const box = $("spawn-unlock");
  if (!box) return;
  const txt = document.createElement("div");
  txt.className = "storetxt";
  txt.textContent = message;
  const slot = document.createElement("div");
  slot.className = "storeslot";
  renderUnlockForm(slot, () => {
    const done = document.createElement("div");
    done.className = "storeretry";
    const note = document.createElement("span");
    note.textContent = "Store unlocked.";
    if (opts && opts.retry === false) {
      // Opened from the account hint, not from a refused spawn: there is nothing to retry. Re-read what the lock hid, so the hint
      // clears (login_state from /api/accounts, box_claude_credential from /api/profiles).
      done.append(note);
      slot.replaceChildren(done);
      spawnCredsRefetch();
      Promise.all([fetchAccounts(), refreshProfilesQuiet()]).then(() => paintSpawnAccount($("spawn-account-row").hidden ? undefined : $("spawn-account").value));
      return;
    }
    const retry = document.createElement("button");
    retry.type = "button";
    retry.className = "btn pri";
    retry.textContent = "Retry";
    retry.onclick = () => { hideSpawnUnlock(); $("spawn").requestSubmit(); };
    done.append(note, retry);
    slot.replaceChildren(done);
    retry.focus();
    spawnCredsRefetch(); // the reach box's Store row clears
  });
  box.replaceChildren(txt, slot);
  box.hidden = false;
  refreshStore(); // the banner behind the dialog shows the same lock
}

// spawnCopyRefusal: the card path has no refusal yet, so the server is asked about the folder in the field for this profile now (not the
// check drawn under the field, which may be about another profile): the refusal it would give, with the server's own suggested copy
// folder and home verdict. null, with the reason on the dialog's error line, when it cannot say.
async function spawnCopyRefusal() {
  try {
    const chk = await api("/api/workspace/check?path=" + encodeURIComponent(getCwd()) + "&profile=" + encodeURIComponent($("agent").value));
    const r = cdRefusalFromCheck(chk);
    if (r) return r;
    setDialogError("spawn-modal", "This folder is no longer a git repo. Press Start again.");
  } catch (e) {
    setDialogError("spawn-modal", "Could not check this folder: " + e.message);
  }
  return null;
}

// spawnOpenFolderPicker: the New session folder field, focused with its list open, for "Choose another folder" (#425). The dialog that asked
// has closed by now, so nothing is open over the field.
function spawnOpenFolderPicker() {
  const input = $("spawn-ws-input");
  if (!input) return;
  input.focus();
  if (spawnWsPicker) spawnWsPicker.open();
}

// spawnNeedsCopy: a git folder reached Start (the cards knew, or the server refused with needs_copy, #371): Start makes, uses or converts
// the project (#414 spec 7), with no private-copy dialog only when the line under the cards said so before Start (R26: the line on
// screen is the start plan's, tierStartLineShown; the phone draws it under its seg, R28) and no check needs the user. The submit's one way in,
// for the card path and the needs_copy retry alike. Resolves
// copyDialogRun's answer ({dir}, {dir, profile} or {dir, profile, rev, created}: the folder the session starts in, and the project
// when it is not the one in the form), or null (the user backed out, chose Host: the card then shows Host and Start is theirs to
// press; or chose a folder: the New session folder is set, or its picker opened, and Start is theirs to press). The workspace becomes the repo, which is what a copy setup of the project is for.
async function spawnNeedsCopy(refusal) {
  const prof = currentProfile();
  const home = window.HOME_DIR || "";
  // useOk on the phone too (R28): when the dialog asks (no line on screen, or a stale one), a project already copying this repo is a Use
  // button, so a phone Start is never left with only a new project for it.
  const r = await copyDialogRun(refusal, { profileName: $("agent").value, profile: prof, home, hostOk: tierHostState(prof).ok, useOk: true, folderOk: true, shown: tierStartLineShown(),
    // The box VM line's "Share this folder…": the form is kept and New session closes, as the start refusal's button does (#387, #424).
    beforeShare: () => { spawnShareDraftSave(); closeDialog("spawn-modal"); } });
  if (!r) return null;
  if (r.use) {
    // A copy that already exists: the dialog only picks it, the way the user's own pick in the form would (the change event). The
    // user presses Start (nothing is made, nothing started). The workspace ends where a made profile leaves it, on the repo: the
    // change moved it to the profile's copy folder, and Start sends that folder for the clone card either way (spawnCwdFor).
    spawnAdoptProfile(r.use, true);
    if (!tierSamePath(getCwd(), refusal.repo, home)) {
      setSpawnCwd(refusal.repo, "");
      onSpawnCwdChanged();
    }
    syncSpawnPreview();
    return null;
  }
  // The dialog closed first, then this runs: the folder the way a pick sets it (the picker re-reads its check), and the user presses Start.
  if (r.folder) {
    setSpawnCwd(r.folder, "");
    onSpawnCwdChanged();
    syncSpawnPreview();
    return null;
  }
  if (r.choose) {
    spawnOpenFolderPicker();
    return null;
  }
  if (r.host) {
    if (drawerDesktop()) tierPick("host");
    else { setSegValue($("runtime-seg"), "host"); tierSegChanged("host"); }
    return null;
  }
  if (!tierSamePath(getCwd(), refusal.repo, home)) {
    setSpawnCwd(refusal.repo, "");
    onSpawnCwdChanged();
  }
  if (r.profile) {
    // R29: a project this Start made is a copy of the one picked, so the form's values are already its own; a project that existed
    // before (used, or a Template's one project converted) starts with its own account and modes, except what the user changed here.
    // A made project is the picked one's copy: when the form holds the picked one's values they are already its own. When it still
    // holds another project's (a stale plan whose line was not redrawn, C4), "" makes spawnSyncValues draw the made project's own.
    if (r.created) spawnValuesOf = spawnValuesOf === (prof && prof.name) ? r.profile : "";
    spawnAdoptProfile(r.profile);
    spawnSyncValues();
  }
  return r;
}

// spawnUndoMade: CuliBox refused the start of a project this Start made, so the project is deleted again (cdRollback, with the rev it was
// made at) and the form goes back to the profile and the folder the Start began on (from = {agent, cwd}), without the deleted project's
// option. The folder matters: picking the made project moved it to that project's copy, and a retry from there would start the
// profile in place in the copy. A retry gets the same plan, the same name and the copy already on disk. True when it was deleted;
// false leaves everything as it was (the project is still there).
async function spawnUndoMade(made, from) {
  if (!(await cdRollback(made))) return false;
  profiles = profiles.filter((p) => p.name !== made.name);
  const sel = $("agent");
  for (const o of Array.from(sel.options)) if (o.value === made.name) o.remove();
  spawnAdoptProfile(from.agent);
  if (from.cwd && !tierSamePath(getCwd(), from.cwd, window.HOME_DIR || "")) {
    setSpawnCwd(from.cwd, "");
    onSpawnCwdChanged();
  }
  refreshProfilesQuiet(); // the list catches up with the server; the line above already dropped the project
  return true;
}

$("spawn").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  if (spawnBusy) return;
  const rs = globalThis.spawnResume; // the past conversation this start is for, null for a new session
  // The workspace field may show text that is not the directory in use: settle
  // it first, never spawn in the previously resolved one (#20).
  if (!rs && spawnHotkeyAction({ text: $("spawn-ws-input").value, cwd: getCwd(), listOpen: spawnWsPicker.isOpen(), highlighted: spawnWsPicker.highlighted() }) === "pick") {
    spawnWsPicker.settle();
    return;
  }
  spawnWsPicker.close(); // the field shows the directory in use; an open list is just left over
  // A box profile with no boxes (or a box whose daemon is down) is not sent: the server would refuse it. The reason is already
  // on the dialog; the error line repeats it so a press does not look dead. The phone is blocked only with no box layer (spawnPhoneGate).
  let gate = syncSpawnGate();
  if (gate.blocked && !gate.noLayer) {
    // The daemon was down when the dialog opened; the server re-checks it live, so Docker may be back since. Ask again before
    // refusing, or the user is stuck until the dialog is reopened. Held busy meanwhile so a second press cannot start a second read.
    spawnBusy = true;
    try { await refreshBoxMeta(); } finally { spawnBusy = false; }
    if (globalThis.spawnResume !== rs) return; // closed meanwhile: what the dialog holds now is not what was pressed
    gate = syncSpawnGate();
  }
  if (gate.blocked) {
    if (drawerDesktop()) {
      spawnWhyReveal(gate); // the reason is beside the button already: no second copy on the error line
      return;
    }
    spawnGateErr = gate.text;
    setDialogError("spawn-modal", gate.text);
    return;
  }
  // Host on a profile with bindings (its default credentials there, not a limit) or box settings Host drops: the Host card already
  // says so (its credentials, Uses and Left out lines), so there is no confirm (#414, spec §7 D5); the request carries the ack. The
  // profile is read from the same card the request is built from.
  const w = spawnWhere();
  const hostDrops = w.runtime === "host" ? tierHostDrops(currentProfile()) : [];
  const hostGuardrail = w.runtime === "host" ? tierHostGuardrail(currentProfile()) : [];
  // A git folder on the clone card of a profile with no copy yet: Start makes, uses or converts the project first (cdStartPlan; the copy
  // dialog only when one of its checks needs the user), then the session starts in its copy. Held busy meanwhile, but outside the
  // "Starting…" state: a second Start while the copy is measured and the project saved must not make a second project, and backing
  // out of the dialog leaves the form as it was.
  const from = { agent: $("agent").value, cwd: getCwd() }; // where this Start began: the form goes back there when a project it made is deleted
  let copied = null;
  let made = null; // the project this Start made, name and rev: deleted again when CuliBox refuses the start (spawnUndoMade)
  // The Start button's busy state (disabled, .busy, aria-busy and its label), from the press until the start resolves or fails (F5):
  // "Preparing…" while Start makes, uses or converts the project (the copy is measured first, up to 15 s), "Starting…" for the POST.
  const goBtn = $("spawn").querySelector('button[type="submit"]');
  const btnBusy = (label) => { if (goBtn) { goBtn.disabled = true; goBtn.classList.add("busy"); goBtn.setAttribute("aria-busy", "true"); goBtn.textContent = label; } };
  const btnIdle = () => { if (goBtn) { goBtn.disabled = false; goBtn.classList.remove("busy"); goBtn.removeAttribute("aria-busy"); spawnSubmitPaint(goBtn, drawerDesktop()); } };
  if (tierConvertNow()) {
    spawnBusy = true;
    btnBusy("Preparing…");
    try {
      const refusal = await spawnCopyRefusal();
      if (refusal) copied = await spawnNeedsCopy(refusal);
    } finally {
      spawnBusy = false;
    }
    if (!copied) {
      btnIdle();
      syncSpawnGate(); // the button is live again: a blocked profile reads blocked
      return;
    }
    if (copied.created) made = { name: copied.profile, rev: copied.rev };
  }
  spawnBusy = true;
  btnBusy(rs ? "Resuming…" : "Starting…");
  const req = spawnPayload({
    agent: $("agent").value, name: $("sess-name").value, cwd: spawnCwdFor(w), options: getOptions(),
    runtime: w.runtime || "", clone: w.clone, prompt: $("spawn-prompt").value,
    replyable: $("spawn-replyable").checked, profile: currentProfile(),
    account: $("spawn-account-row").hidden ? "" : $("spawn-account").value,
    hostDropsBindings: hostDrops.length > 0 || hostGuardrail.length > 0,
    // #375, #414 D8, R30: on Host, the list the Host lines show ([] included), the default until Change was used; null on Box.
    hostOwnLogin: spawnOwnLoginToSend(),
    resume: rs,
  });
  // Only this form asks: a folder outside every root becomes one when the session starts (the server decides, and only for
  // this signed-in browser). Duplicate, the bearer API and scripts never send it, nor does the phone (spawnAddsRoot).
  if (spawnAddsRoot()) req.add_root = true;
  if (copied) {
    Object.assign(req, { runtime: "box", clone: true, cwd: copied.dir }, copied.profile ? { agent: copied.profile } : {});
    delete req.host_own_login; // a Box clone has no machine login to take
  }
  const draft = $("spawn-prompt").value;
  // The dialog closes the moment the session exists, before the toast: a
  // fixed-position toast renders *beneath* a modal dialog's backdrop, so an Undo
  // offered while the dialog is still up is unreachable.
  const closeSpawn = () => {
    closeDialog("spawn-modal");
    $("sess-name").value = "";
    $("spawn-prompt").value = "";
  };
  // The POST made the session: whatever fails after it, its project stays (Restart needs it).
  let started = false;
  const spawnStarted = (s) => { started = true; closeSpawn(s); };
  hideSpawnUnlock();
  hideSpawnNotShared();
  // A Keychain refusal left on the line by the previous try is stale now; any
  // other note there (profiles could not be refreshed) is not ours to clear.
  if (spawnUnavailMsg && $("spawn-err").textContent === spawnUnavailMsg) setDialogError("spawn-modal", "");
  spawnNextClear(); // a refusal's line with its next-step control (#425) goes the same way
  spawnUnavailMsg = "";
  // The POST returns only once the session exists (#36): say it is working.
  const prog = $("spawn-progress");
  const rt = rs ? w.runtime : req.runtime || (currentProfile() || {}).runtime || "";
  const t0 = Date.now();
  const paintProg = () => { prog.textContent = spawnProgressText((Date.now() - t0) / 1000, rt, !!rs); };
  paintProg();
  prog.hidden = false;
  let progTimer = setInterval(paintProg, 1000);
  // The retry's plan (the conversion dialog, or a quiet measure and save) runs without the progress line and with Start reading
  // "Preparing…", as on the card path (F5), then "Starting…" again.
  const spawnPreparing = () => {
    clearInterval(progTimer);
    prog.hidden = true;
    btnBusy("Preparing…");
  };
  const spawnBusyAgain = () => {
    spawnBusy = true;
    btnBusy("Starting…");
    prog.hidden = false;
    progTimer = setInterval(paintProg, 1000);
  };
  try {
    // A needs_copy refusal (a git folder the page did not know about: the phone, a stale check) opens the same dialog once, then the
    // start is sent again, from the profile's new copy. Backing out ends the try with the dialog as it was.
    let toSend = req;
    for (let again = true, asked = false; again;) {
      again = false;
      try {
        // Past sessions stays up behind the dialog until the session is there; it has nothing to ask.
        if (rs) await spawnSession(req, { onCreated: () => spawnResumeStarted(rs), resume: true, stay: psUp() });
        else await spawnSession(toSend, { onCreated: spawnStarted, remember: true });
      } catch (e) {
        if (rs || asked || !spawnRefusedNeedsCopy(e.status, e.code) || !e.body || !e.body.repo) throw e;
        asked = true;
        spawnPreparing();
        spawnBusy = true; // as on the card path: no second Start while the copy is measured and the project saved
        const got = await spawnNeedsCopy(e.body);
        if (!got) break;
        if (got.created) made = { name: got.profile, rev: got.rev };
        spawnBusyAgain();
        toSend = Object.assign({}, req, { runtime: "box", clone: true, cwd: got.dir }, got.profile ? { agent: got.profile, options: getOptions() } : {});
        // R29: the account and options the form shows now (spawnNeedsCopy drew another project's own; a made copy keeps the form's).
        if (got.profile) {
          const acct = $("spawn-account-row").hidden ? "" : $("spawn-account").value;
          if (acct) toSend.account = acct;
          else delete toSend.account;
        }
        again = true;
      }
    }
  } catch (e) {
    // Before every branch below. CuliBox refused the start with its JSON reason, so nothing started: a project this Start made is deleted
    // again and the form goes back to the profile it began on (spawnUndoMade). A project that existed before (used or converted) is
    // never deleted. Any other failure (the network, a deadline, a proxy's page) may have started the session: its project stays, since
    // Restart needs it, and is remembered so New session opens on it next time (desktop, F4). Not the last spawn: Welcome stays. Its
    // own try: a full storage must not cost the error handling.
    const undone = !!made && !started && cdRollbackOK(e) && (await spawnUndoMade(made, from));
    if (made && !undone && drawerDesktop()) try { localStorage.setItem(SPAWN_TRIED_KEY, JSON.stringify({ agent: made.name })); } catch (_) {}
    if (rs && (globalThis.spawnResume !== rs || spawnResumeSays(e))) {
      spawnResumeRefused(rs, e);
    } else if (dkSpawnErrKind(e) === "notice") {
      // Desk is not CuliBox's yet (#397): its create, not-ours or repair notice, never a start in a folder it has not made.
      closeSpawn();
      spawnPromptKeep(draft); // reopening New session restores the typed first message
      await dkRefresh();
      const kind = dkNoticeKind(dkDesk);
      if (kind) dkOpenNotice(kind);
      else showToast(e.message, { error: true });
    } else if (spawnRefusedLocked(e.status, e.code)) {
      showSpawnUnlock(e.message); // dialog and form values stay as they were
    } else if (spawnRefusedNotShared(e.status, e.code)) {
      showSpawnNotShared(e.body || { error: e.message }); // dialog and form values stay as they were
    } else if (spawnRefusedRestarting(e.status, e.code)) {
      // The VM is restarting: the sentence says so; follow the apply so the sidebar banner appears.
      setDialogError("spawn-modal", e.message);
      if (typeof startVMApplyPoll === "function") startVMApplyPoll();
    } else if (spawnRefusedUnavailable(e.status, e.code)) {
      // Keychain failure: nothing to type. The sentence names the fix; the dialog
      // and form values stay as they were.
      spawnUnavailMsg = e.message;
      setDialogError("spawn-modal", e.message);
    } else if (spawnRefusedBoxUnavailable(e.status, e.code)) {
      // The containment refusal (no box layer, the daemon went away since the page loaded, egress control down, ...): the
      // dialog stays open with the form as it was (name, first message, workspace, options) and the line says why in plain
      // words; the server's sentence is shown as it is when the page has nothing plainer. The phone too: its raw sentence never reaches a toast.
      // The server's `next` (#425) is the one control after the line: Try again, End N sessions…, Set up box…, and so on.
      spawnUnavailMsg = spawnBoxRefusalLine({ message: e.message, metaLoaded, boxRuntime, boxUnavailableReason, boxDaemonReason, boxNextStep });
      spawnShowRefusal(spawnUnavailMsg, e.body);
      refreshBoxMeta().then(syncSpawnPreview); // the reason may have changed since the page loaded; the block follows it
    } else if (spawnRefusedFailed(e.status, e.code)) {
      // The generic failure (#425): the server's scrubbed reason stays in the dialog, on the phone too, and Report it… is the step.
      spawnUnavailMsg = spawnFailedLine(e.message);
      spawnShowRefusal(spawnUnavailMsg, e.body);
    } else if (spawnRefusedNamesInput(e.status, e.code) && drawerDesktop()) {
      // A refusal about the folder, account or program the user chose (a copy folder, a profile setting a box cannot honour, an
      // account with no token, a program that is not installed): the dialog stays open with the form as it was so the choice can
      // change. The phone keeps its toast (F4).
      spawnUnavailMsg = spawnInputRefusalLine(e.code, e.message);
      spawnShowRefusal(spawnUnavailMsg, e.body); // a tagged one (a context-mount change) carries its step too (#425)
    } else {
      closeSpawn();
      const keeps = spawnPromptKeep(draft); // reopening New session restores it
      // The desktop sentence drops toastFailText's closing period for the note, and
      // only when there is a note.
      const kept = keeps && draft.trim() ? " — your first message is kept" : "";
      const f = toastFailText("start the session", e);
      showToast("Spawn failed: " + e.message + kept, { error: true, human: kept ? f.text.replace(/\.$/, "") + kept : f.text, detail: f.detail });
    }
  } finally {
    clearInterval(progTimer);
    prog.hidden = true;
    spawnBusy = false;
    btnIdle();
    spawnNextEnable(); // the refusal's control, if the start left it on the line, can be pressed again
    syncSpawnGate(); // the button is live again: a blocked profile reads blocked
  }
});
// The row's actions menu. One persistent node outside the list, rebuilt on
// every open — the list is replaced wholesale every few seconds, so a menu
// nested in a row would be torn out from under the pointer. Items close over
// the session id and name, never over a row element, so a rebuild underneath an
// open menu changes nothing.
let sessionMenuSid = null;
let sessionMenuAnchor = null;
// The session whose sidebar row's ⋯ opened the open menu (null when a pane header's ⋯, the tab
// switcher or nothing did): that ⋯ reads expanded, whichever node the row is by then.
let sessionMenuRowSid = null;

function sessionMenuId() { return sessionMenuSid; }

// rowMenuOpenFor: whether the menu open right now hangs from this session's sidebar row.
function rowMenuOpenFor(sid) {
  const menu = $("session-menu");
  return !!sid && sessionMenuRowSid === sid && !!menu && menu.classList.contains("open");
}

// syncRowMenuExpanded: the row ⋯ whose menu is open says aria-expanded="true" (desktop.css keeps it
// shown and draws it pressed, m5-1), every other row's says "false". Found by session id, not by the
// node the menu was opened from: the list rebuilds a row under an open menu (paintCompactRow sets
// the same state on the new node).
function syncRowMenuExpanded() {
  for (const kb of document.querySelectorAll("#sessions .drow .kbtn[aria-expanded]")) {
    const li = kb.closest(".drow");
    kb.setAttribute("aria-expanded", li && rowMenuOpenFor(li.dataset.sid) ? "true" : "false");
  }
}

function closeSessionMenu(restoreFocus) {
  const menu = $("session-menu");
  if (menu) menu.classList.remove("open");
  const a = (typeof svPanelDrop === "function" && svPanelDrop()) || sessionMenuAnchor; // the saved panel's ⋯ is the one drawn last
  sessionMenuSid = null;
  sessionMenuAnchor = null;
  sessionMenuRowSid = null;
  syncRowMenuExpanded();
  if (a && a.menuOpen) a.menuOpen(false);
  // Focus goes back where it came from, but only when the trigger is still on
  // the page: a poll may have replaced the row while the menu was open.
  if (restoreFocus && a && a.isConnected) a.focus();
}

// runSessionAction is the one dispatch table behind BOTH the desktop
// #session-menu and the mobile actions sheet (openActionsSheet): `action` is
// one of menuItems(s)'s ids (rename/files/attribution/copycwd/newpane/
// interrupt/replies-on/replies-off/restart/duplicate/end) plus the
// mobile-only "open-terminal". Neither caller may duplicate a handler here —
// a second copy is exactly the drift this extraction exists to prevent.
function runSessionAction(action, s) {
  const name = s.name || s.id;
  const run = {
    // Resolved from the session id at call time, never from a captured row or
    // anchor: the list rebuilds under an open menu/sheet every few seconds
    // (neither is in holdList()), so by the time an item is chosen the
    // trigger that opened it may already be sitting in a detached subtree.
    // `sessionRowFor` looks up whatever row is live right now.
    rename: () => { const li = sessionRowFor(s.id); const nm = li && li.querySelector(".nm"); if (li && nm) startRename(li, nm, s); },
    // Through syncTreeToRoot, not a setFtRoot + ftLoadRoot pair of its own: that
    // pair is missing the dpClose() the real re-root does, and that close is
    // load-bearing. setFtRoot writes the root input's value programmatically and
    // fires no "input" event, so a fuzzy search debounced a moment earlier lands
    // AFTER the re-root and renders its hits underneath a path value.
    //
    // No follow-key: this is an explicit request and must re-root even when the
    // tree is already following this session, and passing none also clears the
    // guard, so the tree resumes following the focused tab at the next focus
    // change. Unawaited from a click handler, hence the catch. Desktop (R5)
    // opens the Files drawer instead, and explicitRoot makes drawerRootTree do
    // the same keyless re-root.
    files: () => {
      if (!mobileActive(window.innerWidth)) { openDrawer("files", s.id, { explicitRoot: true }); return; }
      // The agent's live worktree when it entered one, as drawerRootTree does.
      const t = terminalTabFor(s.id);
      const live = t ? treeFollowTarget(t) : null;
      const root = (live && live.root) || treeCwd(s.cwd, undefined, s.cwd_resolved);
      if (root && rootableCwd(root)) syncTreeToRoot(root).catch(() => {});
      mobileFilesSet(s.id); // the dock's marks for this session, until a root is picked by hand
      setMobileScreen("files");
    },
    // Desktop: the Activity view, whose right column carries Context by tool.
    attribution: () => { if (!mobileActive(window.innerWidth)) openPaneView(s.id, "activity"); else openSteerFor(s.id); },
    copycwd: () => copyPath(s.cwd),
    newpane: () => openTerminal(s.id, name, { newPane: true }),
    "mark-unread": () => { seenMark(s, lookedAtIds().has(s.id)); paintRowsSeen($("sessions"), lastSessions, Date.now()); },
    // Mobile-only: jump to (attaching if needed) and focus this session's
    // terminal, switching the phone off the sheet's originating screen.
    // openTerminal is the existing open-or-focus chokepoint (tabs.js) and
    // already flips the mobile screen to "terminal" itself when active, so
    // there is nothing left to duplicate here.
    "open-terminal": () => openTerminal(s.id, name, { agent: true }),
    interrupt: () => interruptSession(s.id),
    "replies-on": () => setRepliesFromMenu(s.id, true),
    "replies-off": () => setRepliesFromMenu(s.id, false),
    restart: () => restartSession(s),
    "update-agent": () => restartSession(s, null, "update-agent"),
    bringhome: () => bringHomeNow(s),
    // Duplicate opens the form prefilled — never a spawn from one click (the
    // workspace IS the containment boundary; see "+ New session" above).
    duplicate: () => openSpawnDialog(s.agent, spawnPrefill(s)),
    end: () => confirmKill(s.id, name),
  };
  const fn = run[action];
  if (fn) fn();
}

// openActionsSheet is the mobile (M5) counterpart to openSessionMenu: same
// session, same runSessionAction dispatch, a bottom sheet instead of a
// floating menu. sheetActions/sheetMeta (sheet.js) are the single source for
// which rows appear and their order/danger flag — this only renders them.
function openActionsSheet(s) {
  openSheet(function (body) {
    const shd = document.createElement("div");
    shd.className = "shd";
    const act = sessionDot(s);
    const dot = document.createElement("span");
    dot.className = act.cls;
    dot.setAttribute("aria-hidden", "true");
    shd.appendChild(dot);
    const nm = document.createElement("span");
    nm.className = "grow";
    nm.textContent = s.name || s.id;
    shd.appendChild(nm);
    const tier = tierBadge(s, boxRuntime);
    if (tier) {
      const tb = document.createElement("span");
      tb.className = "bdg tier " + (tier.tone === "danger" ? "host" : "box");
      tb.textContent = tier.text;
      tb.title = tier.title;
      shd.appendChild(tb);
    }
    const ab = acctBadgeEl(s);
    if (ab) shd.appendChild(ab);
    const awsb = awsBadgeEl(s);
    if (awsb) shd.appendChild(awsb);

    // Meta line: model/effort/context% come from the terminal TAB bound to
    // this session (a session has none of its own — see usage.js/tab.usage()),
    // the same source renderSession and the 5b chip strip already read from.
    // cwd/started come from sheetMeta(s); only cwd is ever non-empty today
    // (Info carries no start time yet), but the join tolerates that.
    const tab = terminalTabFor(s.id);
    const u = tab && typeof tab.usage === "function" ? tab.usage() : null;
    const meta = sheetMeta(s);
    const parts = [
      u && u.model ? String(u.model) : "",
      u && u.effort ? "effort " + u.effort : "",
      u && typeof u.pct === "number" ? u.pct + "% of context" : "",
      meta.cwd ? shortPath(meta.cwd) : "",
      meta.started,
    ].filter(Boolean);
    const ml = document.createElement("div");
    ml.className = "sheet-meta";
    ml.textContent = parts.join(" · ");

    body.append(shd, ml);

    // The remote MCP servers a box left out (#409): one amber row that opens in place, with the same lines and Allow as the Access tab.
    const prof = Array.from(profiles || []).find((p) => p && p.name === s.agent) || null;
    const mcp = s.runtime === "box" ? mcpLeftOutLines(s.bundle_drops, prof, s.agent) : null;
    if (mcp) body.append(sheetMCPRow(s, mcp));

    for (const a of sheetActions(s)) {
      const row = document.createElement("button");
      row.type = "button";
      row.className = "arow" + (a.danger ? " dgr" : "");
      const gl = document.createElement("span");
      gl.className = "gl";
      gl.setAttribute("aria-hidden", "true");
      const gi = menuIconSvg(a.icon);
      if (gi) gl.append(gi);
      const lbl = document.createElement("span");
      lbl.textContent = a.label;
      row.append(gl, lbl);
      row.onclick = () => { closeSheet(); runSessionAction(a.id, s); };
      body.appendChild(row);
    }
  }, { height: "min(556px, 88dvh)" });
}

// sheetMCPRow: the sheet's "N MCP servers left out" row (#409). A button (aria-expanded) over a body that is empty while closed and
// holds accMCPLines while open; a press or an Allow confirm redraws only that body, never the sheet. Open on an Allow confirm closes the
// sheet first (beforeOpen), then the phone editor opens on the project.
function sheetMCPRow(s, m) {
  const wrap = document.createElement("div");
  const head = document.createElement("button");
  head.type = "button";
  head.className = "arow mcp-row tone-warn";
  const gl = document.createElement("span");
  gl.className = "gl";
  gl.setAttribute("aria-hidden", "true");
  const lbl = document.createElement("span");
  lbl.textContent = mcpLeftOutWord(m.lines.length);
  head.append(gl, lbl);
  const detail = document.createElement("div");
  let open = false;
  let asked = null;
  const ask = {
    get asked() { return asked; },
    set: (name, focus) => {
      asked = name;
      paint();
      const want = focus && Array.from(detail.querySelectorAll("button")).find((b) => b.dataset.acAct === focus.act && (b.dataset.acConn || "") === focus.conn);
      if (want) want.focus();
    },
    beforeOpen: () => closeSheet(),
  };
  const paint = () => {
    head.setAttribute("aria-expanded", open ? "true" : "false");
    gl.textContent = open ? "\u25be" : "\u25b8";
    detail.replaceChildren();
    if (open) detail.append(accMCPLines(m, s.agent, ask));
  };
  head.onclick = () => { open = !open; if (!open) asked = null; paint(); };
  paint();
  wrap.append(head, detail);
  return wrap;
}

// openReplySheet is the mobile (M4) counterpart to togglePeek's inline
// composer: the same last-message fetch, the same three quick replies, the
// same sendState/replyTextError gate, and the same sendReplyFor send path —
// a bottom sheet instead of an inline row under the session, because a phone
// has no room to expand a row in place without losing the list underneath it.
//
// Gating is single-sourced and fail-closed: `refresh()` below is the only
// place that computes send.disabled and the caption text, from the same
// sendState/replyTextError peek.js already ships to the desktop composer.
// Control and caption are written by the same call, so they cannot disagree.
//
// repaintReplySheet re-runs the open sheet's refresh() from the 3s poll, as
// repaintSteerRail does for the rail: paint-only, so a half-typed reply keeps
// its text and caret. null when no reply sheet is open; a stale one (the sheet
// closed or now shows something else) clears itself.
let repaintReplySheet = null;
function openReplySheet(s) {
  // pendingNow mirrors togglePeek's li.dataset.peekPending: whether the
  // session is inside a tool call right now. There is no session-list field
  // for it (only the /peek response carries it) — seed from the lastPeek
  // cache so the gate is never briefly wrong about a session already seen,
  // then refresh it for real once the fetch below lands.
  let pendingNow = !!(lastPeek && lastPeek.id === s.id && lastPeek.pending);

  openSheet(function (body) {
    // Session-identity header (M4): activity dot + session name + tier badge,
    // the same trio openActionsSheet's .shd builds — so a reply sheet opened
    // straight from the M1 card still says which session it is talking to.
    const shd = document.createElement("div");
    shd.className = "shd";
    const sact = sessionDot(s);
    const sdot = document.createElement("span");
    sdot.className = sact.cls;
    sdot.setAttribute("aria-hidden", "true");
    shd.appendChild(sdot);
    const snm = document.createElement("span");
    snm.className = "grow";
    snm.textContent = s.name || s.id;
    shd.appendChild(snm);
    const stier = tierBadge(s, boxRuntime);
    if (stier) {
      const stb = document.createElement("span");
      stb.className = "bdg tier " + (stier.tone === "danger" ? "host" : "box");
      stb.textContent = stier.text;
      stb.title = stier.title;
      shd.appendChild(stb);
    }
    const sab = acctBadgeEl(s);
    if (sab) shd.appendChild(sab);
    const sawsb = awsBadgeEl(s);
    if (sawsb) shd.appendChild(sawsb);

    const flab = document.createElement("div");
    flab.className = "flab";
    flab.textContent = "Last message";

    const box = document.createElement("div");
    box.className = "msgbox";
    box.textContent = lastPeek && lastPeek.id === s.id ? lastPeek.text : "Loading…";

    // Replies off (server kill-switch, /api/meta): the sheet is read-only — the
    // header, the full text and Open terminal. No opt-in, Send or quick replies
    // are built, so refresh() has nothing to paint and returns at once.
    const repliesOn = globalThis.repliesEnabled === true;
    const qkButtons = [];
    let ta = null, send = null, note = null, optin = null, qk = null;
    let optinCb = null, optinBusy = false; // the opt-in box, and whether its POST is in flight

    // Enable-replies toggle (I1 regression fix). Replyable defaults false and
    // the ONLY control that grants it is this checkbox — pre-5c it lived in
    // the inline peek composer the desktop still shows; on mobile the summary
    // tap now opens this sheet instead, so the toggle must move here too or a
    // default session's Send stays disabled forever with no way to enable it.
    // Same POST /api/sessions/<id>/replyable the desktop cb makes; on success
    // s.replyable flips and refresh() re-evaluates the gate (Send/qk enable
    // when the session is also waiting). The phone design left this control out,
    // but "UI fidelity never breaks function" — this restores a regressed
    // capability, kept compact and consistent with the sheet's style.
    if (repliesOn) {
      optin = document.createElement("label");
      optin.className = "sheet-optin";
      const cb = document.createElement("input");
      cb.type = "checkbox";
      cb.checked = !!s.replyable;
      const optinText = document.createElement("span");
      optinText.textContent = "Enable replies for this session";
      optin.append(cb, optinText);
      optinCb = cb;
      cb.onchange = async () => {
        const want = cb.checked;
        let changed = false;
        optinBusy = true;
        try {
          const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/replyable", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ replyable: want }),
          });
          if (!res.ok) throw new Error(String(res.status));
          s.replyable = want;
          changed = true;
        } catch (_) {
          cb.checked = !want; // the server is the truth; put the box back
          showToast("Could not change the reply setting", { error: true });
        }
        // refresh() gates on the poll's copy (sheetGateInput): fetch it now so
        // the new replyable and the server's reply_ready land before it runs.
        try { if (changed) await refreshSessions(); } finally { optinBusy = false; }
        refresh();
      };

      // Quick replies: same three labels, same digit-only payload as the
      // inline composer's qk row (togglePeek, above) — sent through the same
      // doSend below, never a second copy of the send path.
      qk = document.createElement("div");
      qk.className = "qk";
      for (const [digit, word] of [["1", "yes"], ["2", "always"], ["3", "no"]]) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "btn";
        b.textContent = digit + " " + word;
        b.title = "Send " + digit;
        b.onclick = () => doSend(digit);
        qk.appendChild(b);
        qkButtons.push(b);
      }

      ta = document.createElement("textarea");
      ta.className = "ta";
      ta.rows = 3;
      ta.placeholder = "Type a reply…";
      // Restore an in-progress draft the same way the inline composer does —
      // replyDrafts is shared module state, so a draft started here survives a
      // later desktop-width resize into the inline composer, and vice versa.
      if (replyDrafts.has(s.id)) ta.value = replyDrafts.get(s.id);
      ta.addEventListener("input", () => {
        replyDrafts.set(s.id, ta.value);
        refresh();
      });
    }

    const wide = document.createElement("div");
    wide.className = "wide";
    const openT = document.createElement("button");
    openT.type = "button";
    openT.className = "btn";
    openT.textContent = "Open terminal";
    openT.onclick = () => { closeSheet(); openTerminal(s.id, s.name); };
    if (repliesOn) {
      send = document.createElement("button");
      send.type = "button";
      send.className = "btn pri";
      send.textContent = "Send ↵";
      send.onclick = () => doSend(ta.value);
      wide.append(openT, send);

      note = document.createElement("div");
      note.className = "sheet-note";

      body.append(shd, flab, box, optin, qk, ta, wide, note);
    } else {
      wide.append(openT);
      body.append(shd, flab, box, wide);
    }

    // refresh() is the ONE place send.disabled and the caption are decided —
    // see the function-level comment above. sendState/replyTextError are the
    // exact same peek.js functions the desktop composer's own refresh() uses.
    function refresh() {
      if (!repliesOn) return; // read-only sheet: no Send, quick replies or caption to paint
      const st = sendState(sheetGateInput(lastSessions, s, pendingNow, sessionsLoaded));
      const errCode = replyTextError(ta.value);
      const gateClosed = !st.enabled;
      // The quick replies are controls too — a session that is not
      // replyable/waiting/free must close them exactly like Send, not just
      // the textarea's own composer. A digit always passes replyTextError,
      // so without this they would stay tappable while the caption below
      // says otherwise.
      send.disabled = gateClosed || !!errCode;
      for (const b of qkButtons) b.disabled = gateClosed;
      // Same three sentences togglePeek's sendReply shows for these exact
      // codes (see its err-branch above) — reused, not reinvented, so the
      // wording an operator learns on desktop still applies here. Control
      // and caption must never disagree: whenever Send is disabled there is
      // always a reason on screen, gating reason or text-validation reason.
      note.textContent = gateClosed ? st.reason
        : errCode === "empty" ? "Type something first."
        : errCode === "newline" ? "One line only — newlines are not sent."
        : errCode === "control" ? "That text contains control characters and was not sent."
        : "";
      note.hidden = !note.textContent;
    }

    // doSend re-checks BOTH gates right before sending — sendState (a quick
    // reply's disabled attribute is the only thing stopping it otherwise;
    // this is the fail-closed backstop, not decorative) and replyTextError
    // (a quick reply's own digit always passes, but Send reads whatever is
    // in the textarea right now) — then reuses sendReplyFor for the actual
    // POST + error mapping, the one send path shared with the desktop inline
    // composer. pendingSends is the SAME module-level latch togglePeek uses,
    // so a send already in flight from the inline composer for this session
    // blocks a second one from the sheet too.
    function doSend(text) {
      if (pendingSends.has(s.id)) return; // a second tap while the first is still in flight
      const st = sendState(sheetGateInput(lastSessions, s, pendingNow, sessionsLoaded));
      if (!st.enabled || replyTextError(text)) { refresh(); return; } // the note already explains why
      pendingSends.add(s.id);
      send.disabled = true;
      for (const b of qkButtons) b.disabled = true;
      sendReplyFor(s, text).then((ok) => {
        pendingSends.delete(s.id);
        if (ok) {
          replyDrafts.delete(s.id); // sent — nothing left to restore
          closeSheet();
        } else {
          // Keep the sheet and the draft — sendReplyFor already toasted why.
          // Do NOT clear ta.value: a rejected send must not lose what the
          // operator typed.
          refresh();
        }
      });
    }

    refresh();
    repaintReplySheet = () => {
      const dlg = document.getElementById("sheet-modal");
      if (!dlg || !dlg.open || !box.isConnected) { repaintReplySheet = null; return; }
      if (optinCb) optinCb.checked = optinChecked(lastSessions, s, optinBusy, optinCb.checked);
      refresh();
    };

    // Live last message + pending flag, the same fetch togglePeek makes on
    // expand — the sheet can be opened straight from the M1 card without the
    // inline composer ever having run, so lastPeek may be stale or absent.
    (async () => {
      let status = 0;
      let payload = null;
      try {
        const res = await fetch("/api/sessions/" + encodeURIComponent(s.id) + "/peek");
        status = res.status;
        if (status === 200) payload = await res.json();
      } catch (_) {
        status = 0;
      }
      const dlg = document.getElementById("sheet-modal");
      // Two ways this fetch can land after it no longer matters: the sheet
      // was closed outright (dlg.open false), or it is still open but was
      // reopened for a different session in the meantime — openSheet's
      // body.replaceChildren() would have detached `box` from the page, the
      // same signal togglePeek reads via peek.isConnected.
      if (!dlg || !dlg.open || !box.isConnected) return;
      const st = peekState(!!s.claude, status, payload);
      box.textContent = st.text;
      syncMaskHint(box, st.text);
      pendingNow = !!(payload && payload.pending);
      lastPeek = { id: s.id, text: st.text, muted: st.kind !== "text", pending: pendingNow };
      refresh();
    })();
  }, { height: "min(648px, 92dvh)" });
}

// kitMenuNodes: the kit menu's children. `own` are the pane's own rows ({label, run}, with an optional
// `icon` kind and a muted `note` at the right), a group of their own when there are any, or several with
// a {sep: true} between them; `items` are menuItems' for the session. A .menu-sep goes
// between groups and nowhere else (menuGroups drops the empty ones).
function kitMenuNodes(own, items, s) {
  const mine = [[]];
  for (const it of own) {
    if (it.sep) { mine.push([]); continue; }
    const b = kitMenuButton(it.label, it.icon || "", false, (e) => { closeSessionMenu(false); it.run(e); });
    if (it.note) {
      const n = document.createElement("span");
      n.className = "menu-kbd";
      n.textContent = it.note;
      b.append(n);
      b.setAttribute("aria-label", it.label + ", " + it.note);
    }
    mine[mine.length - 1].push(b);
  }
  const groups = mine.filter((g) => g.length);
  for (const g of menuGroups(items)) {
    // Close first, then act: an action that opens a dialog would otherwise leave the menu
    // floating over it.
    groups.push(g.map((it) => kitMenuButton(it.label, menuIcon(it.id), it.danger, () => { closeSessionMenu(false); runSessionAction(it.id, s); })));
  }
  const nodes = [];
  groups.forEach((g, i) => {
    if (i > 0) nodes.push(kitMenuSep());
    nodes.push(...g);
  });
  return nodes;
}

// `extra` (optional) are pane-level rows ({label, run}) shown above the session's own, for a
// narrow pane header that has no room for their buttons; `s` may then be null (a pane of files
// has no session). Desktop draws the kit menu (F12); the phone keeps the flat .mi list.
function openSessionMenu(anchor, s, extra) {
  const menu = $("session-menu");
  if (!menu) return;
  const desktop = !mobileActive(window.innerWidth);
  // Desktop only: a shell listed under its parent gets the short shell menu.
  const nestedShell = !!s && desktop && isNestedShell(s, lastSessions);
  const markUnread = desktop && typeof seenCanMark === "function" && seenCanMark(s);
  const items = s ? menuItems(s, { nested: nestedShell, markUnread }) : [];
  let nodes;
  if (desktop) {
    nodes = kitMenuNodes(extra || [], items, s);
  } else {
    const own = (extra || []).filter((it) => !it.sep).map((it) => {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "mi";
      b.setAttribute("role", "menuitem");
      b.textContent = it.label;
      b.onclick = () => { closeSessionMenu(false); it.run(); };
      return b;
    });
    nodes = own.concat(items.map((it) => {
      const b = document.createElement("button");
      b.type = "button";
      b.className = it.danger ? "mi dgr" : "mi";
      b.setAttribute("role", "menuitem");
      b.textContent = it.label;
      // Close first, then act: an action that opens a dialog would otherwise
      // leave the menu floating over it.
      b.onclick = () => { closeSessionMenu(false); runSessionAction(it.id, s); };
      return b;
    }));
  }
  if (typeof svPanelDrop === "function") svPanelDrop(); // the saved panel may be in it
  menu.replaceChildren(...nodes);
  sessionMenuSid = s ? s.id : null;
  placeSessionMenu(menu, anchor);
}

// placeSessionMenu opens #session-menu under `anchor` (above it if it would
// clip) and focuses its first item. Shared by the session menu and the pane
// header's tab switcher, which reuses the same element and its closing rules.
// An anchor that shows whether its menu is open (the pane header's shells arrow) has a menuOpen(on).
function placeSessionMenu(menu, anchor) {
  if (sessionMenuAnchor && sessionMenuAnchor.menuOpen) sessionMenuAnchor.menuOpen(false); // another button's menu was open
  sessionMenuAnchor = anchor;
  if (anchor.menuOpen) anchor.menuOpen(true);
  // A sidebar row's ⋯ hangs the menu from the whole row (m5-1: below it, the menu's right edge on
  // the row's), not from the 24px button, so the menu never covers the row's own sub-line.
  const row = anchor.closest ? anchor.closest("#sessions .drow") : null;
  sessionMenuRowSid = row ? row.dataset.sid || null : null;

  menu.classList.add("open"); // must be visible before it can be measured
  syncRowMenuExpanded();
  // Rows sit anywhere down the rail, so a menu opened near the bottom flips
  // above its row rather than clipping. The height has to be measured AFTER the
  // items are in, because the item list varies per session.
  const pos = menuPlace((row || anchor).getBoundingClientRect(), menu.offsetWidth, menu.offsetHeight, window.innerWidth, window.innerHeight, row ? ROW_MENU_GAP : MENU_GAP);
  menu.style.left = pos.left + "px";
  menu.style.top = pos.top + "px";
  // Focus lands on the first item. The precedent popover in this app leaves
  // focus on the trigger, which puts its own items somewhere unpredictable in
  // the tab order — acceptable for a menu of file actions, not for one whose
  // last item ends a running agent.
  const first = menu.querySelector(".menu-item, .mi");
  if (first) first.focus();
}

// toggleSessionMenuAt: a ⋯ that opens the session menu, and closes it again
// when pressed while its own menu is open.
function toggleSessionMenuAt(anchor, s, extra) {
  const menu = $("session-menu");
  if (menu && menu.classList.contains("open") && sessionMenuAnchor === anchor) { closeSessionMenu(true); return; }
  openSessionMenu(anchor, s, extra);
}

// kitTabRow: one row of the desktop tab switcher, a .menu-row of the tab as a kit row (its kind's glyph in
// the icon slot, its title, a session's tier chip, a check and aria-current on the shown one) and its own
// close. The kind and tier are tabSwitchFacts' (#365): the Claude mark or the shell's terminal as on a
// sidebar row, a file's kind glyph (fileIcon, as the Files tree draws it), else (a session of unknown kind) the pane header's terminal glyph; the tier
// chip is the sidebar's, glyph then word, and the word stays in the row's accessible name.
function kitTabRow(cell, t) {
  const row = document.createElement("div");
  row.className = "menu-row";
  const b = kitMenuButton(t.title(), "", false, () => { closeSessionMenu(false); cell.pick(t); });
  const facts = tabSwitchFacts(t, lastSessions, profiles);
  let glyph;
  if (facts.kind === "claude") glyph = uiIcon(ICON_LOCKED["agent-claude"]);
  else if (facts.kind === "shell") glyph = uiIcon(ICON_LOCKED.shell);
  else if (facts.kind === "file") glyph = fileIcon((t.path || "").split("/").pop() || t.title(), false, false, 13);
  else glyph = uiIcon(ICON_PANE_TAB.terminal);
  b.children[0].append(glyph);
  if (facts.tier) {
    const c = document.createElement("span");
    c.className = "menu-tier dchip " + (facts.tier.key === "host" ? "host" : "box");
    c.setAttribute("data-tier", facts.tier.key);
    const word = document.createElement("span");
    word.textContent = facts.tier.label;
    c.append(deskChipIcon(facts.tier.key), word);
    b.append(c);
  }
  b.title = t.kind === "viewer" ? (typeof vpDisplayPath === "function" ? vpDisplayPath(t.path) : t.path) || t.title() : t.title();
  if (t === cell.activeTab) {
    b.setAttribute("aria-current", "true");
    const ck = document.createElement("span");
    ck.className = "menu-check";
    ck.setAttribute("aria-hidden", "true");
    ck.append(menuIconSvg("check"));
    b.append(ck);
  }
  const x = document.createElement("button");
  x.type = "button";
  x.className = "menu-x btn btn-ghost btn-icon btn-sm";
  x.append(uiIcon(ICON_ACTION.close));
  x.title = t.kind === "terminal" ? "Close tab (the session keeps running)" : "Close tab";
  x.setAttribute("aria-label", "Close " + t.title());
  x.onclick = () => { closeSessionMenu(false); cell.closeTab(t); };
  row.append(b, x);
  return row;
}

// openTabSwitcher: the pane header's `name ▾ · N` menu. One row per tab in the
// pane (the shown one marked), each with its own close. Same element and the
// same outside-click / Escape / arrow rules as the session menu. Desktop draws
// the kit menu; the header that opens it exists on desktop only, so the phone's
// flat .mi rows below are only a fallback for a window narrowed under it.
function openTabSwitcher(anchor, cell) {
  const menu = $("session-menu");
  if (!menu) return;
  if (menu.classList.contains("open") && sessionMenuAnchor === anchor) { closeSessionMenu(true); return; }
  const desktop = !mobileActive(window.innerWidth);
  const rows = desktop ? cell.tabs.map((t) => kitTabRow(cell, t)) : cell.tabs.map((t) => {
    const row = document.createElement("div");
    row.className = "mi-row";
    const b = document.createElement("button");
    b.type = "button";
    b.className = "mi" + (t === cell.activeTab ? " cur" : "");
    b.setAttribute("role", "menuitem");
    b.textContent = (t.kind === "terminal" ? "\u25B8 " : "") + t.title();
    b.title = t.kind === "viewer" ? (typeof vpDisplayPath === "function" ? vpDisplayPath(t.path) : t.path) || t.title() : t.title();
    b.onclick = () => { closeSessionMenu(false); cell.pick(t); };
    const x = document.createElement("button");
    x.type = "button";
    x.className = "mi-x";
    x.textContent = "\u00D7";
    x.title = t.kind === "terminal" ? "Close tab (the session keeps running)" : "Close tab";
    x.setAttribute("aria-label", "Close " + t.title());
    x.onclick = () => { closeSessionMenu(false); cell.closeTab(t); };
    row.append(b, x);
    return row;
  });
  if (typeof svPanelDrop === "function") svPanelDrop(); // the saved panel may be in it
  menu.replaceChildren(...rows);
  sessionMenuSid = null; // not about one session: the list poll must not close it
  placeSessionMenu(menu, anchor);
}

// sessionRowAction: what clicking a session's sidebar row does. A nested shell is revealed beside its parent (docked); any other
// session opens as a pane. Shared with the Analytics page's session rows, so both do the same thing.
function sessionRowAction(s, nested) {
  return nested ? revealShell(s.id) : openTerminal(s.id, s.name);
}

// sessionRowFor(id): the live row for a session id, or null if none is on
// screen right now (killed, exited, or a poll rebuilt without it). Looked up
// by data-sid rather than captured as a DOM reference, on the same grounds
// syncSelectedRow already does its own scan this way: the list is replaced
// wholesale every few seconds, independently of anything holding onto a node
// from an earlier render.
function sessionRowFor(id) {
  const ul = $("sessions");
  if (!ul) return null;
  for (const li of ul.children) {
    if (li.classList && li.classList.contains("srow") && li.dataset.sid === id) return li;
  }
  return null;
}

document.addEventListener("click", (e) => {
  const menu = $("session-menu");
  if (!menu || !menu.classList.contains("open")) return;
  // The anchor is the ⋯ button, and a click on its glyph lands on the <svg> (or its shape) inside it: contains, not ===.
  const a = sessionMenuAnchor;
  if (!menu.contains(e.target) && !(a && a.contains(e.target))) closeSessionMenu(false);
});
document.addEventListener("keydown", (e) => {
  const menu = $("session-menu");
  if (!menu || !menu.classList.contains("open")) return;
  if (e.key === "Escape") { e.preventDefault(); closeSessionMenu(true); return; }
  // Arrow navigation, which the app's other popover does not have. Same reason
  // as the focus move above: reaching a destructive item must not depend on
  // tabbing blindly through the document. Rows only: a kit menu's .menu-sep
  // separators are not items, so the keys step over them (kitmenu.js).
  kitMenuKeys(menu, e);
});

// confirmKill is the guarded entry point (the tab strip's kill button, the
// command palette, and the row menu's End session… item). killSession itself
// stays unguarded: Undo on a fresh spawn must not ask twice.
async function confirmKill(id, name) {
  const shells = liveShellsOf(id, lastSessions);
  // The desktop dialog names what ends and what is left (frame M5.2); the phone keeps its short question.
  // A nested companion shell keeps the short question on desktop too: its copy says "the agent stops",
  // and a shell has no agent. So does a top-level session whose profile runs a plain shell (bash, zsh, ...; the
  // profile is looked up by the session's agent, none found means the agent copy). shortPath reads the same
  // window.HOME_DIR every other path on the page does; a session with no cwd (or one the list no longer holds)
  // gives no Files note.
  const session = lastSessions.find((s) => s.id === id);
  const shellSession = !!session && spawnIsShellProfile(profiles.find((p) => p.name === session.agent));
  const mobile = mobileActive(window.innerWidth);
  // End asks only when something is at stake: a running agent, live shells, or clone work not home yet. An exited
  // session with none of those ends at once on the desktop (a shell has no clone work, so it follows the same rule).
  const nh = session && session.clone_of ? sessionNotHomeLine(session) : "";
  if (!mobile && !endNeedsAsk(session, shells.length, nh)) { await killSessions([id]); return; }
  const outcome = await askChoice(mobile || shellSession || isNestedShell(session, lastSessions)
    ? killDialogOpts(name, id, shells.length, { notHome: nh, profile: session && session.agent, phone: mobile })
    : killDialogDeskOpts(name, id, shells.map((s) => shellLabel(s, lastSessions)), session && session.cwd ? shortPath(session.cwd) : "",
      { exited: !!(session && session.exited), notHome: nh, profile: session && session.agent }));
  // "End session only" leaves the shells running as top-level rows (the parent
  // is gone, so nothing nests them any more).
  const ids = killIdsFor(outcome, id, shells);
  await killSessions(ids);
}

// killSessions: End both (R25). On the desktop, two or more ids share ONE pending toast, "Ending <name> and
// shell 1…", which becomes "Ended <name> and shell 1" naming only what ended; a failed id keeps today's error
// toast. Every step is killSession's: `batch` only swaps its own toast for a collector. Each id is marked
// ended-by-me up front, so the poll that lands while the parent's DELETE is still running cannot announce
// "Ended" for a shell this tab is also ending. The phone keeps one toast per session.
// opts.skipGone: an id the server no longer knows (404) is done, not a failure: the goal (it is not running) is met (#425 End sessions).
async function killSessions(ids, opts) {
  const skipGone = !!(opts && opts.skipGone);
  if (ids.length < 2 || mobileActive(window.innerWidth)) { for (const sid of ids) await killSession(sid, skipGone ? { skipGone: true } : undefined); return; }
  const labels = new Map(ids.map((sid) => {
    const s = (lastSessions || []).find((x) => x.id === sid);
    return [sid, (s ? shellLabel(s, lastSessions) : "") || sid];
  }));
  const now = Date.now();
  for (const sid of ids) if (!killing.has(sid)) endedMark(endedByMe, sid, now);
  const done = pendingToast("Ending " + shellEndList(ids.map((sid) => labels.get(sid))) + "…");
  const items = [];
  const batch = { skipGone, collect: (sid) => (result) => items.push({ sid, result }) };
  for (const sid of ids) await killSession(sid, batch);
  const ok = items.filter((i) => !i.result.opts.error && !i.result.opts.gone);
  const bad = items.filter((i) => i.result.opts.error);
  if (ok.length) {
    done({ msg: "Ended " + shellEndList(ok.map((i) => labels.get(i.sid))), opts: { desktopOnly: true } });
  } else if (bad.length) {
    done(bad.shift().result);
  } else {
    done(); // every id was already being ended: nothing to say
  }
  for (const i of bad) showToast(i.result.msg, i.result.opts);
}

// batch: {collect(id) -> done(result), skipGone}. skipGone works without a collector too (a single id): a 404 then ends the pending toast
// and says nothing.
async function killSession(id, batch) {
  if (killing.has(id)) return; // already tearing down: ignore repeat clicks
  killing.add(id);
  endedMark(endedByMe, id, Date.now()); // the poll that sees it gone must not announce "Ended"
  // A boxed session's docker stop can take seconds: a toast covers the wait
  // after the pending delay. It starts here, at the click, so the 300ms clock
  // is not spent on the re-render below. done(result) (in finally) turns it
  // into the outcome: on the desktop the same stack entry becomes "Ended <name>"
  // or the error (F64: a sentence, the raw text behind Copy details); the phone
  // gets "End failed: <raw>" only, since the row leaving says it ended.
  const sess = (lastSessions || []).find((s) => s.id === id);
  const name = (sess && (sess.name || sess.id)) || id;
  const done = batch && batch.collect ? batch.collect(id) : pendingToast("Ending " + name + "…");
  let failure = null;
  let result = { msg: "Ended " + name, opts: { desktopOnly: true } };
  try {
    await refreshSessions(); // re-render → row shows "ending…"
    await api("/api/sessions/" + encodeURIComponent(id), { method: "DELETE", timeoutMs: ACTION_TIMEOUT_MS });
  } catch (e) {
    failure = e;
    const f = toastFailText("end " + name, e);
    result = { msg: "End failed: " + e.message, opts: { error: true, human: f.text, detail: f.detail } };
    // End all on the stopped banner (stoppedbanner.js) asks to skip an id that is already gone: a 404 is then done, not a failure.
    if (batch && batch.skipGone && e && e.status === 404) { failure = null; result = batch.collect ? { msg: "", opts: { gone: true } } : null; }
  } finally {
    done(result);
  }
  if (failure) {
    killing.delete(id);
    // A refusal or a failure leaves it running: a later end is not ours. A request that got no answer in time (#257) may
    // still finish, and the poll that then sees the session gone must not announce "Ended" for what this tab ended: the
    // mark stays and expires by itself (ENDED_BY_ME_MS).
    if (!failure.timedOut) endedByMe.delete(id);
    await refreshSessions();
    return;
  }
  killing.delete(id);
  closeTerminal(id);
  await refreshSessions(); // session gone → row removed
}

// --- quick shell -------------------------------------------------------------
// "+ Shell" starts a companion shell of the cell's terminal neighbour through
// POST /api/sessions/{id}/shell, which takes the directory, tier and parent
// link from that session server-side (one path for desktop and mobile, so the
// parent link exists everywhere). placement: "below" | "right" docks it in the
// pane holding its parent, "own" gives it a pane; mobile opens it as a tab,
// exactly as before docks existed (shellSpawnRoute). "dock" docks at the side the
// parent session's dock already has, "below" for its first one (#431).
// Per-cell (not global) in-flight guard: a double click on one window is ignored,
// but +sh on another window still works instead of dying silently.
const shellSpawning = new WeakSet();
//
// trigger: the button that was clicked, when one stays on screen. It shows the
// wait itself ("Starting shell…") and its re-entry guard replaces the caller's
// own disabled/finally dance. Without one (palette, keyboard) a toast covers
// the shell request after the pending delay.
//
// label: the text the trigger shows while pending. Icon-sized buttons (the dock
// "+", the "+sh" chip) pass "…" so they do not grow into a sentence; if a re-render
// detaches the trigger, the wait is a toast, which always reads "Starting shell…".
//
// It answers the new session once it is shown, or null when there is none (refused, already starting, or a question is on screen).
async function spawnShellIn(cell, placement = "dock", trigger, label = "Starting shell…") {
  if (!window.shellProfile || !cell || shellSpawning.has(cell)) return null;
  if (closePageHolds(() => spawnShellIn(cell, placement, trigger, label))) return null;
  if (trigger) return withPending(trigger, label, () => spawnShellRun(cell, placement, false), "Starting shell…");
  return spawnShellRun(cell, placement, true);
}

async function spawnShellRun(cell, placement, toastWait) {
  shellSpawning.add(cell);
  const typingAt = keysHeld();
  let at = null;
  try {
    // Only a gate and the form fallback's preselection now: the shell endpoint
    // picks the profile itself, server-side.
    // Re-read the profile name instead of trusting the boot-time cache: the server
    // withholds it once a stored profile takes over the seed's name, and profiles
    // can be created after this page loaded.
    const profile = await currentShellProfile();
    if (!profile) { showToast("No shell template available, check the console log.", { error: true }); return null; }
    const neighbour = await resolveCellNeighbour(cell);
    const plan = shellSpawnPlan(neighbour);
    if (plan.mode === "form") {
      // Nothing to sit beside: there is no context to inherit, so let the user
      // choose one rather than guessing a directory that may not be containable.
      openSpawnDialog(profile);
      return null;
    }
    const done = toastWait ? pendingToast("Starting shell…") : () => {};
    let s;
    try {
      s = await api("/api/sessions/" + encodeURIComponent(neighbour.id) + "/shell", { method: "POST", timeoutMs: ACTION_SLOW_TIMEOUT_MS });
    } finally {
      done();
    }
    await refreshSessions(); // the strip's "shell N" label reads the new list
    at = typingAt();
    // The cell can be destroyed while we await (applyCap collapses windows, a pane
    // can be removed). Attaching to a detached cell would leak a live xterm + socket
    // that is never rendered, so fall back to normal placement instead.
    const alive = cells.includes(cell);
    // No parent_id: the target had ended (or lost its parent), so the server
    // opened an unlinked shell in its directory. Nothing to dock beside.
    const route = shellSpawnRoute(placement, mobileActive(window.innerWidth), !!s.parent_id);
    if (route === "tab" || route === "own") {
      if (alive) setFocusedCell(cell);
      openTerminal(s.id, s.name, route === "own" ? { newPane: true } : undefined);
      return s;
    }
    // "dock" names no side: the session's dock keeps its own (#431). Only a
    // named side (+ Shell right) sets it.
    const side = route === "dock" ? null : route;
    // The server answers with the real parent (a shell's own target is
    // flattened to its parent). No pane holds it (e.g. "+ Shell" in a shell's
    // own pane whose agent is closed): open the parent and dock beside it, as a
    // sidebar click does, so a dock's host is always the shell's parent.
    if (dockShellBesideParent(s, side)) return s;
    revealShell(s.id);
    const host = dockHolding(s.id);
    if (host && side) host.setDockPlacement(side);
    else if (!terminalTabFor(s.id)) openTerminal(s.id, s.name); // not in the list yet: never leave it unshown
    return s;
  } catch (e) {
    // 403 / 404 / 409 carry the server's sentence ("no shell profile").
    const f = toastFailText("start a shell", e);
    showToast("Shell failed: " + e.message, { error: true, human: f.text, detail: f.detail });
    if (spawnRefusedLocked(e.status, e.code)) refreshStore();
    return null;
  } finally {
    keysBack(at);
    shellSpawning.delete(cell);
  }
}

// revealShell(id) shows a companion shell from its sidebar row: activated
// where it already is (its dock, or a tab), else docked in the pane holding
// its parent, else the parent is opened first and the shell docked beside it.
// A docked shell whose parent's tab is behind another in that pane brings the
// parent's tab to the front first (revealPlan "open-parent").
// Mobile opens it like any session (openTerminal undocks a docked one).
// Every branch reuses an open tab: a second attach would supersede the first.
function revealShell(id) {
  // Once, here: "open-parent" makes two calls that each close the page, and a second ask while the first is open is
  // refused as Keep (askDialog's busy guard), which would drop the shell step. With the page shut, they ask nothing.
  if (closePageHolds(() => revealShell(id))) return;
  const s = lastSessions.find((x) => x.id === id);
  if (!s) return;
  const parent = s.parent_id ? lastSessions.find((p) => p.id === s.parent_id) || null : null;
  // `active`: revealPlan brings the parent's tab to the front when another tab is in front of it (a dock is drawn only
  // under its parent).
  const model = paneShellModel();
  const plan = revealPlan(model, s.id, parent, mobileActive(window.innerWidth));
  if (plan === "open-parent") openTerminal(parent.id, parent.name);
  if (plan === "open" || !dockShellBesideParent(s)) openTerminal(s.id, s.name);
}

// resolveCellNeighbour falls back to the server when a terminal tab exists but hasn't
// resolved its cwd yet (TerminalTab fetches it asynchronously). Without this, a
// +sh right after opening a session silently lands in default_cwd instead of the
// session's directory: the failure the feature exists to prevent.
// resolveCellNeighbour returns the session a quick shell should sit beside:
// the whole record, because "+sh" inherits the tier as well as the directory.
async function resolveCellNeighbour(cell) {
  // Mirror cellCwd's precedence exactly: active tab first, then newest backwards.
  // Picking a different terminal here would open the shell in another session's
  // directory, which is the bug this function exists to prevent.
  const act = cell.activeTab;
  let term = act && act.kind === "terminal" && act.id ? act : null;
  for (let i = cell.tabs.length - 1; !term && i >= 0; i--) {
    const t = cell.tabs[i];
    if (t.kind === "terminal" && t.id) term = t;
  }
  if (!term) return null;
  try {
    const list = await api("/api/sessions");
    return (list || []).find((x) => x.id === term.id) || null;
  } catch (_) {
    return null;
  }
}

// currentShellProfile re-fetches the server's verdict, falling back to the cached
// value only if the request fails (so a network blip doesn't disable the button).
async function currentShellProfile() {
  try {
    const meta = await api("/api/meta");
    globalThis.repliesEnabled = !!(meta && meta.replies === true);
    window.shellProfile = (meta && meta.shell_profile) || "";
    applyBoxMeta(meta);
    metaLoaded = true;
    configCwd = (meta && meta.default_cwd) || "";
    cloneUnavailable = (meta && meta.clone_unavailable) || "";
    bundleImports = !!(meta && meta.bundle_imports);
    refreshEmptyState();
    if (typeof dkPaint === "function") dkPaint(); // the Desk buttons say why boxes cannot start, now that the box fields are known
    cells.forEach((c) => c.renderBar()); // reflect a profile that appeared/disappeared
  } catch (_) { /* keep the cached value */ }
  return window.shellProfile;
}

// --- settings: font sizes ----------------------------------------------------
const FS_SURFACES = ["terminal", "code", "markdown", "filetree"];
// The sample carries its own size rather than reading a CSS variable, because
// one of the four surfaces has no variable to read: the terminal size is
// pushed straight into xterm, not onto the document.
function paintFsSample(surface) {
  const s = document.querySelector('[data-fs-sample="' + surface + '"]');
  if (s) s.style.fontSize = fontPrefs.get(surface) + "px";
}
function bumpFs(surface, delta) {
  fontPrefs.set(surface, fontPrefs.get(surface) + delta);
  const val = document.querySelector('.fs-val[data-fs="' + surface + '"]');
  if (val) val.value = fontPrefs.get(surface);
  paintFsSample(surface);
}
// fsShortcutsLabel draws "Shortcuts", the row label the Appearance frame (M2.5) puts beside the Keyboard shortcuts
// button. Desktop copy comes from here and not from index.html, which the phone also shows; app.css hides the node
// below the breakpoint. Once: initSettings runs at boot and again on Reset.
function fsShortcutsLabel() {
  if ($("fs-kbd-lbl")) return;
  const btn = $("kbd-open-settings");
  if (!btn) return;
  const lbl = document.createElement("span");
  lbl.id = "fs-kbd-lbl";
  lbl.className = "lbl";
  lbl.textContent = "Shortcuts";
  btn.before(lbl);
}
function initSettings() {
  fsShortcutsLabel();
  for (const s of FS_SURFACES) {
    const val = document.querySelector('.fs-val[data-fs="' + s + '"]');
    if (val) val.value = fontPrefs.get(s);
    paintFsSample(s);
  }
  document.querySelectorAll("#settings [data-fs]").forEach((el) => {
    const s = el.dataset.fs;
    if (el.classList.contains("fs-inc")) el.onclick = () => bumpFs(s, +fontPrefs.STEP);
    else if (el.classList.contains("fs-dec")) el.onclick = () => bumpFs(s, -fontPrefs.STEP);
    else if (el.classList.contains("fs-val")) el.onchange = () => { if (el.value.trim() !== "") fontPrefs.set(s, el.value); el.value = fontPrefs.get(s); paintFsSample(s); };
  });
  const reset = $("fs-reset");
  if (reset) reset.onclick = () => { fontPrefs.reset(); initSettings(); };
}

// --- boot --------------------------------------------------------------------
// The open dock is sized from the window (dockLayout), so it is laid out BEFORE the terminals fit: registered first, it
// runs first. Without it fitAll measures at the old dock width and the grid's ResizeObserver refits a frame later at
// the new one, which sends the PTY two sizes for one drag step. The phone has no dock and does not run it.
window.addEventListener("resize", () => { if (drawerState.open && drawerDesktop()) { positionDrawer(); dockTakeKeys(); } });
window.addEventListener("resize", () => drawerBackLate());
window.addEventListener("resize", fitAll);
// The desktop's empty grid says "Start"; index.html keeps the phone's "Spawn" (founder call 1, Plan 7).
{
  const ph = document.querySelector("#grid > .placeholder");
  if (ph && !mobileActive(window.innerWidth)) ph.textContent = "Start or open a session. Panes appear here.";
}
// Analytics view (button revealed by initEnv only when the feature is enabled).
$("analytics-open").addEventListener("click", openAnalytics);
$("side-analytics").addEventListener("click", openAnalytics);
$("side-audit").addEventListener("click", () => openAudit());
$("side-palette").addEventListener("click", openPalette);
paintSideHints();
// "$ today" is a glance, so it refreshes on a slow clock; skipped while hidden.
setInterval(() => { if (!document.hidden) paintSideCost(); }, 5 * 60 * 1000);
{
  // Re-scan: the phone's button in the modal's head and the page's in its own (index.html #an-rescan).
  const anRefresh = $("analytics-refresh");
  if (anRefresh) anRefresh.addEventListener("click", () => anRescan(anRefresh));
  const anRescanBtn = $("an-rescan");
  if (anRescanBtn) anRescanBtn.addEventListener("click", () => anRescan(anRescanBtn));
  // Tab bar: switch the active analytics tab and re-render from cached data
  // (no refetch — the window data is already loaded).
  const anTabs = $("an-tabs");
  if (anTabs) anTabs.addEventListener("click", (e) => {
    const b = e.target.closest("button[data-antab]");
    if (!b) return;
    anSetTab(b.dataset.antab);
  });
  // The desktop page's view switch, range, Compare and Custom range row (analytics.js wires them).
  anWirePage();
}
// Layout buttons 1/2/4 → set the max-window cap (auto-split grows up to it).
// The header's group (mobile); the sidebar top's layout button and its menu (desktop) are sidechrome.js's.
for (const grp of document.querySelectorAll(".layouts")) {
  grp.addEventListener("click", (e) => {
    if (e.target.dataset && e.target.dataset.cols) applyCap(Number(e.target.dataset.cols));
  });
}
initSideLayout();
applyCap(4); // default: auto-split up to 4 windows
initDialogs();
initSplitter();
initWidthSplitter();
// Pane collapse state reads live session state (waitingCount, via
// renderCollapsedSummaries) for the Sessions bar's pip, so it cannot run
// until lastSessions is initialized — this is why the call lives down here
// in the boot sequence rather than up near the sidebar-toggle wiring, where
// lastSessions's declaration has not been reached yet.
// The legacy keys are read through bootFlags (deskshell.js): on desktop the stored
// collapse is ignored (the pre-paint classes are cleared here, desktop.css
// neutralises them until then) and a stored Access rail is never opened.
const bootKeys = bootFlags(deskStorage(), mobileActive(window.innerWidth));
applyCollapsed(bootKeys.ignoreCollapsed ? { sessions: false, files: false } : readCollapsed());
// The steer rail's own persisted state. It lives down here for the same reason
// applyCollapsed does — opening the rail paints it, which reads lastSessions,
// whose declaration is not reached until this point in the boot sequence — and
// it is deliberately NOT a pre-paint <head> script: the rail is a right-hand
// panel, so arriving a frame late shifts nothing, and the four hand-mirrored
// parses already in <head> are enough to keep in step.
// bootFlags already absorbed a storage backend that throws, and opening the rail
// paints it, so a rendering failure here is NOT swallowed: it would present as
// "the rail just doesn't restore", with nothing in the console. Desktop never
// opens it (Access is a pane view there).
if (bootKeys.openAccess) setSteerOpen(true);
initSpawnControl();
initSpawnWsPicker();
initPalette();
loadProfiles();
loadWorkspaces();
loadOptionDefs().then(newProfile);
// Restore the grid from the last visit, once the live session list is known.
// A failed list is retried once (the loadProfiles/initEnv pattern): restoring
// against an unknown server would open tabs for sessions that may be gone, so
// on a second failure we give up on restoring and just re-arm saving.
(async function restoreBoot(retry = true) {
  const sessions = await refreshSessions();
  if (sessions === null) {
    if (retry) { setTimeout(() => restoreBoot(false), 2000); return; }
    endRestore(false); // never persist the empty boot grid over a real snapshot
    bootRestoreDone = true;
    refreshEmptyState();
    return;
  }
  // finally: a throwing restore must not keep the empty state silent for the
  // life of the page (it waits on bootRestoreDone).
  try {
    // The dock's stored tabs are read here, now that the list says which sessions
    // exist (and never on the give-up path above, which therefore never writes them).
    dockRestore(sessions);
    // The shell docks' states too (#431), before the grid that docks them.
    shellDocksRestore(sessions);
    restoreLayout(sessions);
    // A dock that was open comes back open, on the focused pane: known only now.
    dockReopen();
  }
  finally { bootRestoreDone = true; refreshEmptyState(); }
})();
initFileTree();
initUpload();
// initMobileShell() lives down here, not up near where it's defined, for the
// same reason applyCollapsed does above: renderMobileNav() reads
// waitingCount(), which reads lastSessions — safe to touch only once the DOM
// is up and the first session poll (restoreBoot, just above) has been wired.
initMobileShell();

// Env signal: show a colored DEV/PROD badge + top strip + tab title, so the
// active environment is unmistakable. Config-driven via /api/meta; empty label
// (no env configured) leaves the UI unchanged.
// One retry: this fetch also carries shell_profile, and a single transient failure
// would otherwise hide the +sh button for the whole page session.
(async function initEnv(retry = true) {
  try {
    const seq = ++credListsSeq; // shares the refresh's sequence, so a slower boot answer cannot overwrite a newer one
    const meta = await api("/api/meta");
    // Whether replies are on gates every reply surface; closed until this answers.
    globalThis.repliesEnabled = !!(meta && meta.replies === true);
    // Whether the server listens on loopback: Settings' notification steps name 127.0.0.1 only then (#207).
    globalThis.listensOnLoopback = !!(meta && meta.loopback_bind === true);
    // Quick-shell profile first: it is independent of the env badge, so it must
    // be captured before the no-badge early return below.
    window.shellProfile = (meta && meta.shell_profile) || "";
    applyBoxMeta(meta);
    metaLoaded = true;
    configCwd = (meta && meta.default_cwd) || "";
    cloneUnavailable = (meta && meta.clone_unavailable) || "";
    bundleImports = !!(meta && meta.bundle_imports);
    refreshEmptyState();
    if (typeof dkPaint === "function") dkPaint(); // the Desk buttons say why boxes cannot start, now that the box fields are known
    if (seq === credListsSeq) applyCredLists(meta); // the Tokens, connections and App pickers, now that the names are known
    const anBtn = $("analytics-open");
    if (anBtn) anBtn.hidden = !(meta && meta.analytics); // only when the feature is on
    const sideAn = $("side-analytics");
    if (sideAn) sideAn.hidden = !(meta && meta.analytics);
    const sideAudit = $("side-audit");
    if (sideAudit) sideAudit.hidden = !(meta && meta.audit); // only with an audit store
    // macOS only: Settings > VM folders (the nav button and the palette entry wait for the server to say the page exists).
    globalThis.vmFoldersOn = !!(meta && meta.vm_folders);
    if (typeof vmaFromMeta === "function") vmaFromMeta(meta && meta.vm_apply); // an apply in flight (or a failed one) shows at once
    const vmTab = document.querySelector('#settings-tabs [data-tab="vmfolders"]');
    if (vmTab) vmTab.hidden = !globalThis.vmFoldersOn;
    sideCostOn = !!(meta && meta.analytics);
    paintSideCost();
    lastRateLimits = (meta && meta.rate_limits) || null;
    renderRateLimits(lastRateLimits); // account 5h/weekly meters in the header
    refreshSessions(); // re-render rows now that the tier label is known
    if (globalThis.repliesEnabled && typeof renderSteerRail === "function") renderSteerRail(); // the rail was built before this answer
    if (window.shellProfile || globalThis.repliesEnabled) cells.forEach((c) => c.renderBar()); // reveal +sh, and the reply strip of a waiting pane
    sysSeeVersion(meta && meta.version);
    docsSetVersion(meta && meta.version); // the Docs links (sidebar, About, Welcome, ...) point at this build's tag
    const ver = $("version-badge"), vl = versionLabel(meta && meta.version);
    if (ver && vl) { ver.textContent = vl; ver.title = "CuliBox " + meta.version; ver.hidden = false; }
    const sideVer = $("side-version");
    if (sideVer && vl) { sideVer.textContent = vl; sideVer.title = "CuliBox " + meta.version; sideVer.hidden = false; }
    if (!meta || !meta.env_label) return;
    const badge = $("env-badge"), strip = $("env-strip");
    badge.textContent = meta.env_label;
    window.__envLabel = meta.env_label; // the status line's lowercase copy reads this
    window.__envColor = meta.env_color; // with the label, this machine's row in the Servers block
    if (typeof srvPaintSelf === "function") srvPaintSelf();
    if (meta.env_color) { badge.style.background = meta.env_color; strip.style.background = meta.env_color; }
    badge.hidden = false;
    const sideEnv = $("side-env");
    if (sideEnv) {
      sideEnv.textContent = meta.env_label;
      // The chip's text colour follows its background (F79): operator config can be
      // any CSS colour, and the stylesheet's white text is unreadable on a pale one.
      // backgroundColor, not the shorthand, so no image or gradient can paint here.
      // The colour is applied only with a text colour picked for it: one the page
      // cannot read back as rgb (oklch(), lab() and color() come back unconverted)
      // is taken off again, so the chip keeps its stylesheet background and text.
      if (meta.env_color && CSS.supports("color", meta.env_color)) {
        sideEnv.style.backgroundColor = meta.env_color;
        const rgb = parseRgb(getComputedStyle(sideEnv).backgroundColor);
        if (rgb) sideEnv.style.color = envTextColor(rgb);
        else sideEnv.style.backgroundColor = "";
      }
      sideEnv.hidden = false;
    }
    strip.hidden = false;
    signalAttention(); // title = (N) [ENV] CuliBox, now that ENV is known
    updateStatusLine();
  } catch (_) {
    if (retry) setTimeout(() => initEnv(false), 2000); // else: no badge, no +sh
  }
})();

fontPrefs.applyCssVars();
initSettings();
initNotifyToggle();
initStore();
setInterval(sessionsTick, 3000);
// U8: crossing the mobile breakpoint (rotate, resize, devtools) changes which
// panes/screens are even in the DOM — mobileshell's own screen classes react
// immediately via CSS, but the sidebar's last-painted rows do not repaint
// themselves, so without this the operator sees last poll's shape for up to
// 3s. matchMedia's change event fires exactly on that edge; the query string
// is built from MOBILE_MAX_PX (mobileshell.js) so it cannot drift from the
// CSS breakpoint or from mobileActive()'s own edge. No new polling — this
// forces one extra refreshSessions() call only on the crossing itself.
// I1: also re-run renderGrid() on the same crossing — it is the one that
// reads currentMaximized() (tabs.js), so a live crossing (not just the next
// boot) re-lays the grid immediately: widening back past the breakpoint with
// a maximized cell restores it for desktop right away, instead of waiting
// for the next action that happens to call renderGrid().
if (typeof mobileMediaQuery === "function" && window.matchMedia) {
  window.matchMedia(mobileMediaQuery()).addEventListener("change", () => {
    // A phone has no pages: the dialog goes home closed, the panes come back. "force": the layout is leaving under
    // the page, so its leave hook (unsaved profile changes) is not asked: it ends the edit and keeps what was typed
    // in memory, for when that profile opens on the desktop page again.
    closePage("force");
    // Mobile's Files screen expects #files-pane back in #sidebar.
    // The pane-collapse html classes follow the layout: the stored state on
    // mobile (as at a fresh load), none on desktop, where app.css's
    // .files-collapsed rule would otherwise hide the tree inside the drawer.
    applyCollapsed(bootFlags(deskStorage(), mobileActive(window.innerWidth)).ignoreCollapsed ? { sessions: false, files: false } : readCollapsed());
    if (mobileActive(window.innerWidth)) restoreDrawerNodes();
    else paintSideCost(); // the footer was skipped while narrow
    paintSteerToggle(); // its meaning changed with the layout (steerRailOpen)
    refreshSessions();
    // F05: the terminals were built at the old width; a desktop's graphite and a phone's black are
    // set on the live xterm objects (pane tabs and docked shells), nothing is rebuilt. Before
    // renderGrid, which may build terminals of its own: this call has dropped the cache, so they read the tokens fresh.
    if (typeof applyTermThemeAll === "function") applyTermThemeAll();
    // Back at desktop width, every open session docks its shells again, a kept
    // one the phone opened as a tab included (#431). A no-op on the phone.
    if (typeof dockAllLinkedShells === "function") dockAllLinkedShells(lastSessions);
    if (typeof renderGrid === "function") renderGrid();
    // The tree's git badges are a button on a desktop and a plain mark on a phone (gitstatus.js gitMarkRow). A status is
    // watch-driven (no poll), so nothing else would rebuild them on the crossing.
    if (typeof gitRepaintRows === "function") gitRepaintRows();
  });
}
// Account limits change slowly and the file only updates when a claude statusLine
// renders — a 30s refresh keeps the % fresh and the countdown ticking without
// hammering /api/meta. Skipped while hidden.
setInterval(async () => {
  if (document.hidden) return;
  try {
    const m = await api("/api/meta");
    sysSeeVersion(m && m.version); // a different build than this tab booted with -> the "updated" banner
    docsSetVersion(m && m.version);
    globalThis.repliesEnabled = !!(m && m.replies === true);
    lastRateLimits = (m && m.rate_limits) || null;
    renderRateLimits(lastRateLimits);
    if (typeof vmaFromMeta === "function") vmaFromMeta(m && m.vm_apply); // the box VM restart: start the global poller if one runs
    // The server re-probes Docker every 15 s: Welcome and the Docker sentences follow it without a reload. boxRuntime cannot change
    // without a restart, and the submit handler re-reads the box fields before it refuses.
    // Not before the first answer has been read (metaLoaded): the globals stay as they are until then.
    if (metaLoaded && m && typeof m === "object") { applyBoxMeta(m); refreshEmptyState(); }
    if (metaLoaded && typeof dkPaint === "function") dkPaint(); // the Desk buttons' box reason follows the same re-probe
  } catch (_) {}
  // The store's lock state moves on the same slow cadence (TTL expiry, a lock
  // or unlock from the CLI), so it rides this tick rather than a timer of its own.
  refreshStore();
}, 30000);

// The one global keyboard dispatcher. shortcuts.js owns the table (which chord,
// which scope, which of terminal / editor / input / dialog / page may fire it);
// shortcutContext (shell.js) says where focus is now; the handlers below say
// what each binding does. Capture phase + stopPropagation (done by the
// dispatcher) because xterm listens on its textarea and forwards every
// combination it does not recognise into the running agent, so a bubbling
// handler would type the key into the process instead of acting on the app.
//
// Inside the dock's Monaco editor the registry still wins: a chord it admits there (Ctrl+Shift+K, F6, ...) is handled here and
// stopped before Monaco's own binding for it (delete line, ...) can also run. The two chords that really are editing commands,
// find and go to line, are Monaco's while it has focus (registrySkipsInEditor, monacokeys.js).
document.addEventListener("keydown", (e) => {
  const inMonaco = !!(e.target && e.target.closest && e.target.closest(".monaco-editor"));
  dispatchShortcut(e, shortcutContext(document.activeElement, dialogsOpen(), !!currentPage(), mobileActive(window.innerWidth)), IS_MAC,
    (id) => registrySkipsInEditor(id, inMonaco));
}, true);

// cellVisible: the cell's own element is attached and laid out. On a mobile
// screen other than the terminal, #grid is display:none but focusedCell still
// points at a cell nobody can see; acting on it would spawn a shell into, or
// change the font of, a hidden pane (spec "Hidden panes"). Returning false
// from a binding hands the key back to the browser.
function cellVisible(cell) {
  return !!(cell && cell.el && cell.el.isConnected && cell.el.getClientRects().length > 0);
}

// Desktop has no sessions pane to collapse; the combo is the sidebar <-> rail
// toggle (spec 7 keeps the binding), and mobile keeps the pane collapse.
bindShortcut("sidebar.toggle", (e, ctx) => {
  if (ctx.mobile) togglePane("sessions"); else toggleSidebar();
  return true;
});

// Desktop: the tree lives in the Files drawer, so the combo toggles that for
// the focused session; mobile keeps the pane collapse.
bindShortcut("files.toggle", (e, ctx) => {
  if (ctx.mobile) togglePane("files"); else toggleDrawer("files", (cellTerminal(focusedCell) || {}).id);
  return true;
});

// Jump to the Nth session. The number addresses the SIDEBAR list, which is the
// numbered thing on screen. The grid's panes are not a usable index: there can
// be fewer panes than sessions, and one pane can stack several.
//
// Ctrl/Cmd+digit, not Alt/Option+digit. A page CAN cancel Ctrl/Cmd+digit in
// Chrome and Firefox (only Ctrl/Cmd+T/N/W are out of reach), while Chrome on
// Linux binds Alt+1..9 to tab selection. Option+digit was dropped on macOS
// because it types [ ] { } | # on German and UK layouts. The sources are in the
// shortcuts.js header.
bindShortcut("session.jump", (e, ctx) => {
  const m = /^Digit([1-9])$/.exec(e.code); // .code, not .key: layout-independent under a modifier
  if (!m) return false;
  const s = jumpTarget(Number(m[1]), jumpOrder(lastSessions, ctx.mobile, deskWsCollapsed));
  // Out of range is a deliberate no-op, not a wrap-around: pressing 7 with four
  // sessions open must not land somewhere arbitrary. The handler still returns
  // true, so the digit is swallowed either way and never falls through to the agent.
  if (s) openTerminal(s.id, s.name);
  return true;
});

// Next that needs you (F69): Mod+Shift+J and the palette's command. Goes to the
// next session blocked on you, then those whose turn is done, in the sidebar's
// order (nextNeedsYou, deskshell.js), and wraps. "Goes to" is exactly what
// Mod+digit does: openTerminal focuses the session's pane or opens it. With
// nothing waiting it does nothing, but the key is still consumed (true), as an
// out-of-range digit is: it must not fall through to the browser's own binding.
function goNextNeedsYou() {
  const s = nextNeedsYou(lastSessions, selectedSessionId());
  if (s) openTerminal(s.id, s.name, { agent: true });
  return true;
}

// Desktop only: the phone has no sidebar groups, so the key is not ours there.
// A held key repeats: swallow it, or it would spin through every waiting session.
bindShortcut("session.nextNeeds", (e, ctx) => {
  if (ctx.mobile) return false;
  if (e.repeat) return true;
  return goNextNeedsYou();
});

// F6 / Shift+F6 (#177 call 12): the region cycle, sidebar (or the rail) -> the focused pane's header + strip -> its
// terminal -> the drawer. regioncycle.js owns the order and the step; this collects which regions are on screen,
// moves focus and paints the kit ring (the one :focus-visible ring, 2px --accent) on the region. It is bound in the
// capture-phase dispatcher above, so xterm never gets the key (it would send ESC[17~).
let regionRing = null; // the element wearing .region-focus now

function regionShown(el) {
  return !!(el && el.isConnected && !el.hidden && el.getClientRects().length > 0);
}

// regionEls: the element of each region that is on screen right now (absent = not shown).
function regionEls() {
  const out = {};
  const cell = focusedCell;
  const rail = $("rail48");
  if (regionShown($("sidebar"))) out.sidebar = $("sidebar");
  else if (regionShown(rail)) out.rail = rail;
  const page = typeof pageNow !== "undefined" && pageNow ? pageNow.dlg : null;
  if (page && regionShown(page)) out.page = page;
  else if (cellVisible(cell)) {
    // With the shell maximized the pane has no header; its write banner, when there is one, still has something to press.
    const head = [cell.bar, cell._elev].find(regionShown);
    if (head) out.header = head;
    if (cellTerminal(cell)) out.terminal = cell.body;
  }
  if (regionShown($("drawer"))) out.drawer = $("drawer");
  return out;
}

// regionHolding: the region that has focus, or null. The strip and the write banner belong to the header.
function regionHolding(els) {
  const ae = document.activeElement;
  if (!ae) return null;
  const cell = focusedCell;
  const header = [cell && cell.bar, cell && cell._elev, cell && cell._strip];
  for (const k of ["drawer", "page", "sidebar", "rail"]) if (els[k] && els[k].contains(ae)) return k;
  if (els.header && header.some((x) => x && x.contains(ae))) return "header";
  if (els.terminal && els.terminal.contains(ae)) return "terminal";
  return null;
}

const REGION_FOCUSABLE = 'button:not([disabled]), a[href], input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

// regionFocus: put focus in region `name` and ring the part of it that took focus.
function regionFocus(name, els) {
  const cell = focusedCell;
  let target = null;
  let ring = els[name];
  if (name === "sidebar") {
    target = document.querySelector("#sessions .srow.sel .nm") || document.querySelector("#sessions .srow .nm") || $("side-new");
  } else if (name === "rail") {
    target = els.rail.querySelector(".ri.on") || els.rail.querySelector(".ri");
  } else if (name === "header") {
    // The ask strip is the part of the header with something to answer; otherwise the first tab or control.
    const strip = regionShown(cell._strip) ? cell._strip : null;
    target = (strip && strip.querySelector(REGION_FOCUSABLE)) || els.header.querySelector(REGION_FOCUSABLE);
    if (target && strip && strip.contains(target)) ring = strip;
  } else if (name === "terminal") {
    const tab = cell.view !== "terminal" && halfOf(cell) !== "shell" ? null : focusedTerminal() || cellTerminal(cell);
    if (tab && tab.term) { tab.term.focus(); target = document.activeElement; }
    else if (cell._viewHost) { cell._viewHost.focus({ preventScroll: true }); target = document.activeElement; }
  } else if (name === "drawer") {
    // Folded, the explorer is its strip: its first button is the way in (the tree's rows are not on screen).
    const folded = $("drawer").dataset.folded === "1";
    target = (folded ? $("drawer-strip-tree") : $("drawer-tree").querySelector('.ft-node[tabindex="0"]')) || $("drawer-x");
  } else if (name === "page") {
    target = els.page.querySelector(REGION_FOCUSABLE);
    if (!target) { els.page.tabIndex = -1; target = els.page; }
  }
  if (!target) return false;
  if (target !== document.activeElement) target.focus();
  regionRingOn(ring);
  return true;
}

function regionRingOn(el) {
  if (regionRing) regionRing.classList.remove("region-focus");
  regionRing = el || null;
  if (regionRing) regionRing.classList.add("region-focus");
}

// The ring is the keyboard-focus cue for a region, so it goes when focus leaves that region.
document.addEventListener("focusin", (e) => {
  if (regionRing && !regionRing.contains(e.target)) regionRingOn(null);
}, true);

function cycleRegion(back) {
  const els = regionEls();
  const order = regionOrder({ sidebar: !!els.sidebar, rail: !!els.rail, header: !!els.header, terminal: !!els.terminal, drawer: !!els.drawer, page: !!els.page });
  const to = regionStep(order, regionHolding(els), back);
  if (!to) return false;
  return regionFocus(to, els);
}

// Desktop only: a phone has no regions. A held key repeats: swallow it, or it would spin round the page.
bindShortcut("ui.regionNext", (e, ctx) => {
  if (ctx.mobile) return false;
  if (e.repeat) return true;
  return cycleRegion(!!e.shiftKey);
});

// Ctrl+Shift+` -> + Shell, docked in the focused window at the side its
// session's dock already has ("below" for a first dock: #431, it never flips a
// Right dock). With no visible focused cell it is not ours: false leaves the key
// alone. A held key over a visible cell is swallowed (true) so it is not typed
// into the terminal, but must not start a shell per repeat.
bindShortcut("shell.below", (e) => {
  if (!cellVisible(focusedCell)) return false; // before the repeat check: a hidden cell answers the same held or not
  if (e.repeat) return true;
  spawnShellIn(focusedCell, "dock");
  return true;
});

// Mod+Shift+Enter -> the half of the focused pane that has the keyboard fills it, or both halves again (tabs.js toggleHalf).
// With no dock there are no halves: the pane is maximized as a whole. Not on a phone, nor with no pane on screen.
bindShortcut("pane.maximize", (e, ctx) => {
  if (ctx.mobile || !cellVisible(focusedCell)) return false;
  if (e.repeat) return true;
  const c = focusedCell;
  if (c._dockShell()) toggleHalf(c, c.focusedShell() ? "shell" : "agent");
  else toggleMax(c);
  return true;
});

// Ctrl+` -> Show terminal: out of the Files dock's Full mode, back to the session's terminal. Only in Full mode: anywhere else
// it is not ours (false hands the key on, to the terminal as it always went).
bindShortcut("dock.showTerminal", () => dockShowTerminal());

// Live zoom the focused pane: Mod + '='/'+' bigger, '-' smaller, '0' reset (Mod
// is Cmd on mac, Ctrl elsewhere). A hidden pane is not zoomed: false hands the
// key back to the browser's own page zoom, as zoomFocused / resetZoomFocused do
// when the focused tab has nothing to zoom.
bindShortcut("zoom.in", () => cellVisible(focusedCell) && zoomFocused(+fontPrefs.STEP));
bindShortcut("zoom.out", () => cellVisible(focusedCell) && zoomFocused(-fontPrefs.STEP)); // key "-" only: Ctrl+_ is readline undo in terminals
bindShortcut("zoom.reset", () => cellVisible(focusedCell) && resetZoomFocused());

bindShortcut("help.open", () => {
  showShortcuts();
  return true;
});

// zoomFocused / resetZoomFocused are the named zoom path, shared by the keyboard
// bindings above and the command palette. Return false when the focused tab has
// nothing to zoom, so the caller can leave the key event alone.
function zoomableTab() {
  // A docked shell with the keyboard zooms itself, not the agent beside it.
  const sh = focusedCell && focusedCell.focusedShell ? focusedCell.focusedShell() : null;
  if (sh) return sh;
  const tab = focusedCell && focusedCell.activeTab;
  return tab && (tab.kind === "terminal" || (tab.kind === "viewer" && tab.zoomVar)) ? tab : null;
}
function zoomFocused(delta) {
  const tab = zoomableTab();
  if (!tab) return false;
  tab.zoom?.(delta);
  return true;
}
function resetZoomFocused() {
  const tab = zoomableTab();
  if (!tab) return false;
  tab.resetZoom?.();
  return true;
}
