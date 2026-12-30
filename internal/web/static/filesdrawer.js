"use strict";

// The desktop Files dock's editor column (spec 5.4): the tab strip, the crumbs and
// the editor under them. The tab's own actions (the ⋯ menu) are the EditorTab's
// (editortab.js), added to the bar's action area; the dock's header keeps the title,
// the session, maximize and close. The tree column is the existing #files-pane, moved
// in by app.js's applyDrawer; this file adds the EditorTabs beside it that belong to
// no cell, so a file can be read and edited without leaving the session's terminal.
// Mobile never sees any of it: #drawer is display:none at <= 700px (app.css), and
// filetree.js only routes a row click here while drawerOwnsFileClicks() says so.
//
// What it owns:
//  - the tab state of every session this page has shown (dockStates, the shape and
//    rules of docktabs.js), and what is stored of it (DOCK_TABS_KEY);
//  - the EditorTabs of the SHOWN session only (dockViewers). A tab gets its viewer
//    the first time it is shown, and keeps it while its session stays on screen:
//    switching tabs hides the viewer (onHide) and attaches the other, so an edit
//    survives (each tab keeps its Monaco model; the editor itself is shared).
//    Another session's tabs are parked: their viewers are disposed and their scroll
//    is remembered in the state;
//  - the dirty-buffer gate every way out of the files goes through
//    (drawerConfirmLeave): switching session, closing the dock and a follow-focus
//    move ask when ANY tab of the shown session holds an edit, and so does closing
//    a dirty tab.
// Thin by design (north star): the tab's own editor, a few tabs.

// session id -> {tabs, active} (docktabs.js). null is a pane of files, which has no
// session: its tabs live here too but are never stored.
let dockStates = new Map();
// The live viewers by tab key, all for dockViewersSid. A tab key is the same string
// in every session, so the map is meaningless without the sid it belongs to.
const dockViewers = new Map();
let dockViewersSid = null;
// The stored tabs have been read (dockRestore, once the session list is known).
// Nothing is written before: parseDock drops every session that is not in the live
// list, so a write from a page that had not read them yet would replace the stored
// tabs with nothing.
let dockLoaded = false;
let dockUnsaved = false; // a change is not written yet; pagehide writes it
// The stored form said the dock was open and nothing on this page has opened or closed it since: dockRestore sets
// it from the stored flag, dockReopen clears it by opening, and any open or close (drawerFilesApply) clears it.
// While it holds, a write keeps the flag true: a phone, or a boot that could not reopen the dock (it would
// have covered the terminals), must not store "closed" over what the desktop last wrote.
let dockOpenKept = false;
let dockSaveTimer = null;
const DOCK_SAVE_MS = 300;
let drawerAsking = false;     // a discard prompt is on screen: never stack a second
// The user answered Cancel to "discard?" on a focus switch: {sid, gens}, the shown
// session and, for each dirty tab, its buffer's generation (EditorTab.generation) then.
// Until focus is back on that session or a buffer changes (or another becomes
// dirty), a later focus event (a click, a terminal's cwd arriving) holds quietly
// instead of asking again.
let drawerKept = null;

function drawerEl(id) { return document.getElementById(id); }

// drawerOwnsFileClicks: a tree row click shows the file here, not in a pane.
// Only on desktop and only while the drawer shows Files (the tree is visible
// nowhere else on desktop; on mobile it is the Files screen, unchanged).
function drawerOwnsFileClicks() {
  return typeof drawerDesktop === "function" && drawerDesktop() && drawerState.open === "files";
}

// --- state --------------------------------------------------------------------

function dockStateOf(sid) { return dockStates.get(sid) || { tabs: [], active: null }; }

// dockSetState keeps `st` as the session's state (no tab: no entry) and notes that
// there is something to store.
function dockSetState(sid, st) {
  if (dockTabsOf(st).length) dockStates.set(sid, st);
  else dockStates.delete(sid);
  dockSaveSoon();
}

// dockTreeOnly: does the session's dock hold no file? Then there is no editor column: the dock is only the tree
// (app.js paintDrawerLayout).
function dockTreeOnly(sid) { return !dockStateOf(sid).active; }

// dockLayoutSync lays the open dock out again when the shown session's first file opened or its last one closed. Before a
// viewer is mounted, so an editor is never measured in a column that is not drawn.
function dockLayoutSync() {
  const dr = drawerEl("drawer");
  if (!dr || dr.hidden || drawerState.open !== "files" || typeof positionDrawer !== "function") return;
  if ((dr.dataset.only === "1") === dockTreeOnly(drawerState.sessionId)) return;
  positionDrawer();
  dockRefit(); // the panes gained or lost the difference
}

function dockViewerList() { return [...dockViewers.values()]; }

// dockHolder: the dock's viewer that is `v` or holds it (an EditorTab mounts a DockFileView for an image, a video, a PDF or a binary file,
// and the view is what other code may hand back as a dock viewer), null for neither.
function dockHolder(v) {
  return v ? dockViewerList().find((x) => x === v || x.inner === v) || null : null;
}
function dockHasViewer(v) { return !!dockHolder(v); }

// dockKeyOf: the key of a live viewer's tab, null for one the dock does not hold.
function dockKeyOf(v) {
  const held = dockHolder(v);
  for (const [key, x] of dockViewers) if (x === held) return key;
  return null;
}

function dockDirtyKey(key) {
  const v = dockViewers.get(key);
  return !!(v && v.dirty && v.dirty());
}

// drawerHasUnsaved: does any tab of the session whose viewers are live hold an
// unsaved edit? (dockLeaveNeedsAsk: a background tab's edit counts as much as the
// shown one's.) beforeunload asks it too, wherever the dock is.
function drawerHasUnsaved() {
  return dockLeaveNeedsAsk(dockStateOf(dockViewersSid), dockDirtyKey);
}

// drawerWouldDiscard: would going from `prev` to `next` drawer state throw away
// a dirty buffer? Leaving the files (drawerLeavesFile), or opening Files for a
// session other than the one the buffers belong to (buffers kept by the crossing
// into mobile, see drawerFilesDetach).
function drawerWouldDiscard(prev, next) {
  if (!drawerHasUnsaved()) return false;
  if (drawerLeavesFile(prev, next)) return true;
  return !!next && next.open === "files" && next.sessionId !== dockViewersSid;
}

// dockDirtyNames: the names of the tabs holding an edit, for the ask.
function dockDirtyNames() {
  return dockTabsOf(dockStateOf(dockViewersSid)).filter((t) => dockDirtyKey(t.key)).map((t) => dockTabLabel(t.path, t.box).name);
}

// drawerConfirmLeave resolves true when the dock's files may be let go: none holds
// an edit, or the user said Discard. One prompt at a time: a second ask on the
// shared dialog would hijack the first (memory ask-dialog-reentrancy), so a
// caller arriving while one is open is simply told no.
async function drawerConfirmLeave() {
  if (!drawerHasUnsaved()) return true;
  if (drawerAsking) return false;
  drawerAsking = true;
  try {
    const names = dockDirtyNames();
    return await askConfirm(discardAsk(names.length === 1 ? names[0] : names.length + " files"));
  } finally {
    drawerAsking = false;
  }
}

// drawerDiscard drops the dirty edits (the user confirmed): each buffer goes back to what is on disk.
function drawerDiscard() {
  drawerKept = null;
  for (const v of dockViewers.values()) if (v.discardEdits) v.discardEdits();
}

// drawerKeptStill: the Cancel still stands: for the same session, every dirty tab
// was dirty then and has not changed since (the editor's generation token, which an
// undo back to the same text restores).
function drawerKeptStill() {
  const k = drawerKept;
  if (!k || k.sid !== dockViewersSid) return false;
  for (const [key, v] of dockViewers) {
    if (!dockDirtyKey(key)) continue;
    if (!k.gens.has(key) || v.generation() !== k.gens.get(key)) return false;
  }
  return true;
}

// drawerHoldOnFollow: focus moved to `next.sessionId` (drawerFollowFocus). True
// when the drawer must stay on its session instead: a dirty buffer, asked
// about now (once), or already kept by a Cancel. Discard follows focus, tree
// included (syncFocusedTree); Cancel records the keep. When its own session has
// ended under the person's typing, nobody asked to go elsewhere: Cancel gives the
// keyboard back to the file, not to the terminal the closing dialog gives it to.
function drawerHoldOnFollow(next) {
  if (!drawerWouldDiscard(drawerState, next)) { drawerKept = null; return false; }
  if (drawerAsking || drawerKeptStill()) return true;
  const at = typeof filesHasKeys === "function" && filesHasKeys() && !terminalTabFor(drawerState.sessionId) ? document.activeElement : null;
  drawerConfirmLeave().then((ok) => {
    if (ok) { drawerDiscard(); syncFocusedTree(); return; }
    if (at) keysBack(at);
    const gens = new Map();
    for (const [key, v] of dockViewers) if (dockDirtyKey(key)) gens.set(key, v.generation());
    drawerKept = { sid: dockViewersSid, gens };
  });
  return true;
}

// drawerFocusSame: focus is on the drawer's own session (again). A keep only
// lasts while focus is away from it.
function drawerFocusSame() {
  drawerKept = null;
  if (drawerState.open === "files") drawerPaint();
}

// drawerKeepsTree: the Files drawer is holding its session against the focused
// pane (a dirty buffer, drawerHoldOnFollow; or a pin on a session that is still
// live, dockFollow), so the tree must not follow focus either: header, viewer
// and tree name one session. syncFocusedTree asks before re-rooting.
function drawerKeepsTree() {
  if (!drawerOwnsFileClicks()) return false;
  const t = typeof cellTerminal === "function" ? cellTerminal(focusedCell) : null;
  const sid = t ? t.id : null;
  if (sid === drawerState.sessionId) return false;
  if (drawerState.pinned && dockFollow({ sid: drawerState.sessionId, pinned: true }, sid, drawerLiveSids()).pinned) return true;
  return drawerHasUnsaved();
}

// drawerSessionWhere: the drawer's session's workspace as far as the page knows
// (its terminal's fetched cwd, else the session list's), {cwd: "", resolved: ""}
// when unknown. resolved is the same record's cwd_resolved (filetree.js treeCwd),
// "" when the folder has no link in it. The last answer stands for a session that has gone from both (ended, while the dock
// stays for an unsaved edit): its folder is still its folder.
let drawerWhereLast = { sid: null, where: null };
function drawerSessionWhere(sid) {
  if (!sid) return { cwd: "", resolved: "" };
  const t = typeof terminalTabFor === "function" ? terminalTabFor(sid) : null;
  const s = (lastSessions || []).find((x) => x.id === sid);
  const where = t && t.cwd ? { cwd: t.cwd, resolved: t.cwdResolved || "" } : { cwd: (s && s.cwd) || "", resolved: (s && s.cwd_resolved) || "" };
  if (!where.cwd && drawerWhereLast.sid === sid) return drawerWhereLast.where;
  if (where.cwd) drawerWhereLast = { sid, where };
  return where;
}

// --- tabs -----------------------------------------------------------------------

// drawerShowFile: show a file in the dock, as a tab of the dock's session. Not an
// ask: opening never discards anything (a dirty tab stays open as a tab).
// opts = {line?, col?, alt?, view?, box?, preview?, pick?, from?, fromDiffer?, differ?}:
//  - preview (true unless false is given): a single click opens a preview tab, which
//    the next single click replaces; a double-click passes false and pins it;
//  - line, col: where a terminal link asked to be, revealed in a viewer that is
//    already open too;
//  - alt: {base, rel} of a relative terminal link (the viewer looks in other
//    checkouts on a 404);
//  - pick, from, fromDiffer, differ: what a resolved terminal link (or Go to file)
//    knows of the file: the list of several, the checkout it came from, the
//    different versions elsewhere (EditorTab, resolveOpenOpts in viewerpath.js);
//  - view: "changes" opens the file's diff vs HEAD (a tree badge's click), in a
//    viewer that is open already too (Changes compares the buffer, so an unsaved
//    edit shows; it says why in a toast when git cannot give the HEAD text);
//    "page" shows an HTML file's page, also in a tab left at its source (Open page);
//  - box: the session id of a file that exists only in that session's box.
// Returns false only for no path.
function drawerShowFile(path, opts) {
  if (!path) return false;
  if (typeof normalizePath === "function") path = normalizePath(path);
  const o = opts || {};
  const sid = drawerState.sessionId;
  const box = typeof o.box === "string" && o.box ? o.box : null;
  const key = dockTabKey(path, box);
  const open = { path, box, preview: o.preview !== false };
  const before = dockStateOf(sid);
  let st = before;
  let next = dockOpen(st, open);
  // A preview tab is replaced silently, so one holding an edit must not be: an edit pins its tab (the host's
  // onEditStart), so this is the second lock. Pinning it here leaves it a tab of its own beside the new one.
  for (const gone of dockRemoved(before, next)) {
    if (!dockDirtyKey(gone)) continue;
    st = dockPin(st, gone);
    next = dockOpen(st, open);
  }
  const had = sid === dockViewersSid ? dockViewers.get(key) : null;
  dockCommit(sid, next);
  dockShow({ user: key, line: o.line, col: o.col, alt: o.alt, view: o.view, pick: o.pick, from: o.from, fromDiffer: o.fromDiffer, differ: o.differ });
  if (had) { // an open viewer is told what the link or the badge asked of it
    if (o.line && typeof had.revealLine === "function") had.revealLine(o.line, o.col, true);
    if (o.view === "changes") had.showChanges(); // says why in a toast when it cannot
    if (o.view === "page" && typeof had.showPage === "function") had.showPage();
  }
  dockTreeFold(); // a file chosen from the column opened off the strip: the column folds again
  return true;
}

// dockShowReview: show the session's All changes tab (reviewall.js), opening it as a tab after the active one when it is not open yet,
// and the section of `path` in it when one is named. Not an ask, like drawerShowFile: nothing is discarded. false when the dock is not
// on that session.
function dockShowReview(sid, path) {
  if (!sid || drawerState.open !== "files" || drawerState.sessionId !== sid) return false;
  dockCommit(sid, dockOpenReview(dockStateOf(sid), sid));
  dockShow();
  const v = dockViewers.get(dockReviewKey(sid));
  if (v && path && typeof v.scrollTo === "function") v.scrollTo(path);
  dockTreeFold(); // a view chosen from the column opened off the strip: the column folds again
  return !!v;
}

// dockOpenSid: the session whose dock a file lands in when it is opened from outside the tree (openFile, openBoxFile: the
// palette, a terminal link, the directory picker): the focused pane's session. A focused pane with no session (an empty one)
// leaves a dock that is open on the session it has (the spec's empty-pane rule), and otherwise there is none (null: a dock
// of its own, whose tabs are never stored).
function dockOpenSid() {
  const t = typeof cellTerminal === "function" ? cellTerminal(focusedCell) : null;
  if (t && t.id) return t.id;
  return drawerState.open === "files" ? drawerState.sessionId : null;
}

// dockOpenFile is the desktop route of every opener that is not a tree row: the dock opens for `sid` (the usual open path:
// the dirty gate for another session's edits, a page view closing, the tree's root), then drawerShowFile shows the file.
// `after` is run by applyDrawer when the drawer has been applied, so a discard ask or a page that held the open first does
// not leave the file opening in the session the dock was on. The viewer takes the keyboard, as the pane viewer did for an
// open the user asked for (a tree row's click does not: the tree keeps its arrow keys). That is a macrotask later: a
// palette pick closes its dialog first, and the dialog's close event (shell.js focusTerminal) hands the caret back to the
// focused pane's terminal after any focus given in this tick. false for no path.
function dockOpenFile(sid, path, opts) {
  if (!path) return false;
  openDrawer("files", sid, {
    after: () => {
      if (drawerShowFile(path, opts)) dockFocusShown();
    },
  });
  return true;
}

// dockFocusShown gives the keyboard to the file the dock shows, a macrotask later (dockOpenFile says why). The viewer
// remembers it when its file is still loading.
function dockFocusShown() {
  setTimeout(() => {
    const v = dockAttached();
    if (v) v.focusReader();
  }, 0);
}

// dockCommit: the session's tab state is now `next`. Viewers of the tabs that are
// gone go with them (a caller has asked about a dirty one), and the state is kept
// and stored. Showing what is now active is dockShow's.
function dockCommit(sid, next) {
  for (const key of dockRemoved(dockStateOf(sid), next)) {
    if (sid === dockViewersSid) dockDropViewer(key);
    dockLeft.delete(dockLeftKey(sid, key)); // a closed tab opens afresh
  }
  dockSetState(sid, next);
}

// dockLeft: what a tab showed when its viewer was let go because its session went out of view (the viewer's leave()): the editor's
// cursor, selection, folds and scroll, Code or Changes, Preview or Source, an image's zoom, the folded sections of All changes. The
// viewer made in its place is given it (`left`), so a session comes back as it was left. For this page only: a reload has the
// stored scroll. One entry per tab, gone when the tab is closed.
const dockLeft = new Map(); // dockLeftKey -> what leave() said

function dockLeftKey(sid, key) { return JSON.stringify([sid, key]); }

// dockLeftTake hands over what the tab was left showing, once.
function dockLeftTake(sid, key) {
  const k = dockLeftKey(sid, key);
  const left = dockLeft.get(k);
  dockLeft.delete(k);
  return left;
}

// dockLeftPrune: the sessions not in `live` are gone, and what their tabs showed with them. A pane of files (null) is no session.
function dockLeftPrune(live) {
  for (const k of [...dockLeft.keys()]) {
    const sid = JSON.parse(k)[0];
    if (sid !== null && !live.has(sid)) dockLeft.delete(k);
  }
}

// dockDropViewer lets go of one viewer.
function dockDropViewer(key) {
  const v = dockViewers.get(key);
  if (!v) return;
  v.dispose();
  v.onUpdate = null;
  v.el.remove();
  dockViewers.delete(key);
  if (!dockViewers.size) dockViewersSid = null;
}

// dockMount builds the viewer of a tab of the shown session: an EditorTab (editortab.js). A tab nobody asked for
// just now (one restored from storage, or one coming back after a park) is
// `restored`: its first read of a file that is gone closes it instead of parking an
// error on a path that no longer exists. `o` says what this very open asked for.
function dockMount(sid, tab, o) {
  const kept = dockLeftTake(sid, tab.key);
  if (tab.review) { // the All changes tab (reviewall.js): no file, a view of the Changes list
    const rv = new ReviewAllTab(sid, { host: drawerToolbarHost, left: kept });
    rv.onUpdate = () => drawerPaint(true);
    dockViewers.set(tab.key, rv);
    dockViewersSid = sid;
    return rv;
  }
  const asked = o.user === tab.key;
  const v = new EditorTab(tab.path, {
    box: tab.box || undefined,
    scroll: asked && o.view === "changes" ? 0 : tab.scroll, // a diff has its own place
    restored: !asked,
    line: asked ? o.line : undefined,
    col: asked ? o.col : undefined,
    alt: asked ? o.alt : undefined,
    pick: asked ? o.pick : undefined,
    from: asked ? o.from : undefined,
    fromDiffer: asked ? o.fromDiffer : undefined,
    differ: asked ? o.differ : undefined,
    view: asked ? o.view : undefined,
    left: asked && (o.line || (o.view && o.view !== "page") || o.pick) ? undefined : kept, // a line or a view asked for is where to be, not the place it was left at; a page keeps what was picked on it
    host: drawerToolbarHost,
  });
  v.onUpdate = () => drawerPaint(true);
  dockViewers.set(tab.key, v);
  dockViewersSid = sid;
  return v;
}

// dockTook: session `from` goes on as `to` (sessionseat.js, which has moved what is stored; drawn by dockTookShow). A file read inside its
// box and All changes ask by the session's id, so their viewers are made again, as they were left. Every other viewer stays whole: an
// edit that is not saved is still there.
function dockTook(from, to) {
  const inBox = "b:" + from + ":", review = "r:" + from;
  const key = (k) => (k.startsWith(inBox) ? "b:" + to + ":" + k.slice(inBox.length) : k === review ? "r:" + to : k);
  const shown = dockViewersSid;
  for (const [k, v] of [...dockViewers]) {
    if (key(k) === k) continue;
    if (typeof v.leave === "function") dockLeft.set(dockLeftKey(shown, k), v.leave());
    dockDropViewer(k);
  }
  if (dockViewersSid === from) dockViewersSid = to || null;
  for (const [k, left] of [...dockLeft]) {
    const [sid, tab] = JSON.parse(k);
    if (sid !== from && key(tab) === tab) continue;
    dockLeft.delete(k);
    if (to) dockLeft.set(dockLeftKey(sid === from ? to : sid, key(tab)), left);
  }
  for (const [sid, st] of dockStates) dockStates.set(sid, seatFilesTook(st, from, to));
  seatMoveMap(dockStates, from, to);
  seatMoveMap(drawerChangedFiles, from, to);
  if (drawerKept && drawerKept.sid === from) drawerKept.sid = to || null;
  if (mobileFilesSid === from) mobileFilesSid = to || null;
  if (to && drawerWhereLast.sid === from) drawerWhereLast = Object.assign({}, drawerWhereLast, { sid: to });
}

// dockTookShow: the dock under the new names.
function dockTookShow() {
  if (drawerState.open === "files") dockShow();
  const sid = drawerDotsSid();
  if (sid) drawerLoadChanged(sid);
}

// dockAttached: the viewer on screen in the column, or null.
function dockAttached() {
  const host = drawerEl("drawer-vhost");
  const on = host ? host.children[0] : null;
  return dockViewerList().find((v) => v.el === on) || null;
}

// dockShow brings the column in step with the state of the shown session: the
// viewer of its active tab (mounted now if it has none) is the one on screen, and the
// one that was is hidden, kept alive. It runs after every change of state and when
// the dock arrives on a session, and costs nothing when nothing changed.
function dockShow(o) {
  const host = drawerEl("drawer-vhost");
  if (!host || drawerState.open !== "files") { drawerPaint(); return; }
  const sid = drawerState.sessionId;
  dockLayoutSync();
  if (dockViewers.size && dockViewersSid !== sid) dockParkAll(); // callers have passed the dirty gate (null is a session too: a pane of files)
  const st = dockStateOf(sid);
  const tab = dockTabsOf(st).find((t) => t.key === st.active) || null;
  let v = tab ? dockViewers.get(tab.key) || null : null;
  const cur = dockAttached();
  if (cur && cur !== v) {
    dockSyncScroll(sid); // the viewer being left keeps the place it was read at
    cur.onHide();
  }
  if (tab && !v) v = dockMount(sid, tab, o || {});
  if (!v) host.replaceChildren();
  else if (host.children[0] !== v.el) {
    host.replaceChildren(v.el);
    v.onShow();
    v.onAttach();
  }
  drawerPaint();
}

// dockParkAll lets go of the viewers of the shown session, remembering each one's
// scroll and what it showed (dockLeft) for when it comes back. `keepDirty` (the crossing into mobile) keeps a
// viewer that holds an edit, detached and whole, instead; `keepAll` (the dock put
// aside while a pane is maximized, app.js drawerAside) keeps every one.
function dockParkAll(keepDirty, keepAll) {
  dockSyncScroll(dockViewersSid);
  for (const [key, v] of [...dockViewers]) {
    if (keepAll || (keepDirty && dockDirtyKey(key))) {
      v.onHide(); // its view is saved and its ⋯ leaves the bar: the buffer stays, detached
      v.el.remove();
      continue;
    }
    if (typeof v.leave === "function") dockLeft.set(dockLeftKey(dockViewersSid, key), v.leave());
    dockDropViewer(key);
  }
}

// dockSyncScroll copies where each live viewer was read into its tab's state (a
// scroll alone writes nothing by itself: the next save, or the page going away,
// takes it).
function dockSyncScroll(sid) {
  if (sid !== dockViewersSid) return;
  const r = dockSyncScrolls(dockStateOf(sid), (key) => {
    const v = dockViewers.get(key);
    return v ? savedScroll(v) : undefined;
  });
  if (!r.changed) return;
  dockStates.set(sid, r.st);
  dockUnsaved = true;
}

// A tab was pressed, double-clicked or closed (dockstrip.js calls these).

function dockActivateTab(key) {
  const sid = drawerState.sessionId;
  const st = dockStateOf(sid);
  if (st.active !== key) {
    dockSyncScroll(sid);
    dockCommit(sid, dockActivate(st, key));
    dockShow();
  }
  const v = dockViewers.get(key);
  if (v) v.focusReader(); // a click on a tab is the user going to read that file
}

// dockPinTab keeps a preview tab: a double-click on it, or its first edit.
function dockPinTab(key) {
  const sid = drawerState.sessionId;
  const st = dockStateOf(sid);
  if (!dockTabsOf(st).some((t) => t.key === key && t.preview)) return;
  dockCommit(sid, dockPin(st, key));
  dockRender();
}

// dockPinViewer: a viewer began an edit (the toolbar host's onEditStart), so its tab
// is kept. Before any later click can reach dockOpen, which replaces a preview tab
// without asking whether it holds anything.
function dockPinViewer(v) {
  const key = dockKeyOf(v);
  if (key) dockPinTab(key);
}

// dockCloseTab closes a tab. One holding an edit asks first (Discard / Cancel); the
// session or the tab may have gone while the ask was open.
async function dockCloseTab(key) {
  const sid = drawerState.sessionId;
  const v = sid === dockViewersSid ? dockViewers.get(key) : null;
  if (v && dockDirtyKey(key)) {
    if (drawerAsking) return;
    drawerAsking = true;
    let ok = false;
    try { ok = await askConfirm(discardAsk(v.name)); } finally { drawerAsking = false; }
    if (!ok || drawerState.sessionId !== sid || dockViewers.get(key) !== v) return;
  }
  dockCommit(sid, dockClose(dockStateOf(sid), key));
  dockShow();
}

// dockCloseViewer closes the tab of a live viewer without asking: the viewer itself
// found its file gone on a restored first read (closeTabEverywhere).
function dockCloseViewer(v) {
  const key = dockKeyOf(v);
  if (key === null) return;
  dockCommit(dockViewersSid, dockClose(dockStateOf(dockViewersSid), key));
  dockShow();
}

// dockForget drops every tab on `path` or under it, in every session: the file was
// deleted or renamed in the app (closeViewersFor), whatever its viewer holds. A box
// file at the same path is another file and stays.
function dockForget(path) {
  if (!path) return;
  const prefix = path.replace(/\/+$/, "") + "/";
  for (const [sid, st] of [...dockStates]) {
    let next = st;
    for (const t of st.tabs) if (!t.box && (t.path === path || t.path.indexOf(prefix) === 0)) next = dockClose(next, t.key);
    if (next !== st) dockCommit(sid, next);
  }
  dockShow();
}

// dockRepointViewer: a dock viewer was re-pointed at another file (#53, repointViewer
// in tabs.js). Its tab keeps its slot under the new path and the viewer's own name,
// id and path follow. false, like repointViewer, when another tab already shows that
// path: that one is shown at the same line and this one closes.
function dockRepointViewer(tab, path, line) {
  const key = dockKeyOf(tab);
  const to = dockTabKey(path, tab.box || null);
  if (key === null || !to) return true;
  const sid = dockViewersSid;
  const st = dockStateOf(sid);
  if (to !== key && dockTabsOf(st).some((t) => t.key === to)) {
    dockCloseViewer(tab);
    drawerShowFile(path, { preview: false, line: line ? line.line : undefined, col: line ? line.col : undefined, box: tab.box || undefined });
    return false;
  }
  dockViewers.delete(key);
  tab.path = path;
  tab.id = "view:" + path;
  tab.name = path.split("/").pop() || path;
  dockViewers.set(to, tab);
  dockSetState(sid, dockRepointTab(st, key, path));
  tab.changed(); // the toolbar's path label, and the strip through onUpdate
  return true;
}

// --- the strip and the crumbs --------------------------------------------------

const dockStripOn = { activate: dockActivateTab, pin: dockPinTab, close: dockCloseTab };

// dockCrumbsReveal: a crumb was pressed: show that folder in the tree. The tree's
// own root only opens the column and shows its top; a folder below it is revealed
// (ftReveal opens down to it); anywhere else, the "/" of a file outside the root
// included, the dock does not re-root the user's tree, and says so.
function dockCrumbsReveal(path) {
  const root = typeof ftRoot === "function" ? ftRoot() : "";
  const where = crumbReveal(path, root);
  if (where === "outside") { showToast("That folder is outside the tree's root"); return; }
  dockTreeReveal(); // a folded explorer cannot show the row: open its column
  if (typeof dockSecOpen === "function") dockSecOpen("tree"); // and a collapsed tree its rows (P3)
  if (where === "root") {
    if (typeof ftBackEnd === "function") ftBackEnd();
    if (typeof ftTreeEl !== "undefined" && ftTreeEl) ftTreeEl.scrollTop = 0;
    return;
  }
  ftReveal(path).then((ok) => { if (!ok) showToast("Could not show that folder in the tree", { error: true }); });
}

// dockRender repaints the strip and the crumbs from the state. Cheap and idempotent
// (the strip reuses its elements): it runs on every change of tabs and on every
// viewer update, git status, root change and Activity answer.
function dockRender() {
  if (typeof dockStripPaint !== "function") return;
  const sid = drawerState.sessionId;
  const on = drawerState.open === "files" && drawerEl("dock-bar");
  const st = on ? dockStateOf(sid) : { tabs: [], active: null };
  const mine = sid === dockViewersSid;
  dockStripPaint(dockTabItems(st, {
    dirty: (key) => mine && dockDirtyKey(key),
    locked: (key) => mine && !!(dockViewers.get(key) && dockViewers.get(key).readOnly),
    code: (path) => (typeof gitStatusCodeFor === "function" ? gitStatusCodeFor(path) : ""),
  }), dockStripOn);
  const tab = dockTabsOf(st).find((t) => t.key === st.active) || null;
  if (!tab || tab.review) { // the All changes tab is no file: no crumbs
    dockCrumbsPaint([], "", null);
    if (typeof editorBlameHeaderPaint === "function") editorBlameHeaderPaint(null);
    return;
  }
  // A box file is in no tree: its crumbs are text, and its path is read from "/".
  const crumbs = crumbsFor(tab.path, tab.box ? null : typeof ftRoot === "function" ? ftRoot() : null);
  const name = typeof drawerSessionName === "function" ? drawerSessionName(sid) : "";
  // A buffer with an unsaved edit says so on the right ("Unsaved · Ctrl+S to save"), in place of "Edited by".
  const live = mine ? dockViewers.get(tab.key) : null;
  const note = live && typeof live.crumbNote === "function" ? live.crumbNote() : "";
  // A file outside the tree's root says so beside the trail (dockreveal.js), never in place of "Edited by".
  const outside = !tab.box && typeof dockRevealOutside === "function" && dockRevealOutside(tab.path);
  dockCrumbsPaint(crumbs, note || editedLabel(drawerChangedFiles.get(sid), tab.path, name, Date.now()),
    tab.box ? null : { reveal: dockCrumbsReveal, revealOutside: typeof dockRevealOutsideGo === "function" ? dockRevealOutsideGo : null }, outside);
  // The file's last commit after "Edited by" (editorblame.js): only a host file's own tab knows it.
  if (typeof editorBlameHeaderPaint === "function") editorBlameHeaderPaint(live && !tab.box ? live : null);
}

// --- what is stored -------------------------------------------------------------

function dockStorage() {
  return typeof drawerStorage === "function" ? drawerStorage() : null;
}

function dockSaveSoon() {
  dockUnsaved = true;
  if (!dockLoaded || dockSaveTimer) return;
  dockSaveTimer = setTimeout(dockSaveNow, DOCK_SAVE_MS);
}

// dockStands: nothing `fn` does to the dock is a reason to store it (tabs.js layoutStands).
function dockStands(fn) {
  const had = dockUnsaved, armed = dockSaveTimer;
  fn();
  if (!armed && dockSaveTimer) { clearTimeout(dockSaveTimer); dockSaveTimer = null; }
  if (!had) dockUnsaved = false;
}

// dockSaveNow writes the tabs of every session, and whether the dock is open, under
// DOCK_TABS_KEY. Never before dockRestore has read what was there (see dockLoaded).
function dockSaveNow() {
  if (dockSaveTimer) { clearTimeout(dockSaveTimer); dockSaveTimer = null; }
  if (!dockLoaded) return;
  dockSyncScroll(dockViewersSid);
  const store = dockStorage();
  if (!store) return;
  try { store.setItem(DOCK_TABS_KEY, serializeDock(dockStates, drawerState.open === "files" || dockOpenKept)); } catch (_) { /* quota or private mode: the tabs just do not survive a reload */ }
  dockUnsaved = false;
}

// dockRestore reads the stored tabs, once the session list is known (restoreBoot):
// a session that is not in it has nowhere to show its tabs and is dropped (parseDock),
// so reading before the list is in would drop them all and the next write would
// store that. A page that gave up on the list never calls this and never writes. A
// session the page already has tabs for keeps them. It also keeps the stored "the dock
// was open" for dockReopen, which restoreBoot calls once the layout is back.
function dockRestore(sessions) {
  const store = dockStorage();
  let raw = null;
  try { raw = store ? store.getItem(DOCK_TABS_KEY) : null; } catch (_) { /* no storage: nothing to restore */ }
  const live = (sessions || []).map((s) => s && s.id).filter((id) => typeof id === "string" && id);
  const parsed = parseDock(raw, live);
  for (const [sid, st] of parsed.map) if (!dockStates.has(sid)) dockStates.set(sid, st);
  dockOpenKept = parsed.open && drawerState.open !== "files";
  dockLoaded = true;
  if (drawerState.open === "files") dockShow(); // the dock was opened before the list arrived
}

// dockAdopt takes tabs the layout migration moved out of the panes (tabs.js restoreLayout: a Map of session id -> state)
// into the dock's own states, after what the session already had (dockMerge), and stores them. Every session in the map is
// running (dockCellSid), so nothing here needs the list. A dock already open on one of those sessions is shown again.
function dockAdopt(map) {
  if (!(map instanceof Map) || !map.size) return;
  for (const [sid, st] of map) dockStates.set(sid, dockMerge(dockStates.get(sid), st));
  dockSaveSoon();
  if (drawerState.open === "files") dockShow();
}

// dockKeepOpen: the layout says Files was open, hidden by a maximize that this load does not restore (tabs.js restoreLayout,
// before dockReopen): it comes back as a dock that was open.
function dockKeepOpen() {
  if (drawerState.open === "files") return;
  dockOpenKept = true;
  dockSaveSoon();
}

// dockReopen: the dock was open when the page went away (the flag dockRestore kept), so it comes back open, on the
// focused pane's session, through the normal open path (openDrawer: the dirty gate, the tree root, positionDrawer).
// restoreBoot calls it after the layout is restored, because the focused pane is not known before. It holds back,
// leaving the stored flag as it is (dockOpenKept), when there is nothing to show it for (no focused session), on the
// phone (it has no dock), when a page view is open, and when the dock would not fit beside the panes (dockForcesFull): a
// reload must not bring the terminals back covered by a Full-mode dock. While a pane, or half of one, is maximized Files
// stays away too, and Restore brings it back (tabs.js maxHoldFiles).
function dockReopen() {
  if (!dockOpenKept || !drawerDesktop()) return;
  // A page the user opened while the boot was still running (Settings, Audit) is theirs: openDrawer would close it, so the
  // dock stays closed on this load and the stored flag stays true (dockOpenKept), for the next one.
  if (typeof currentPage === "function" && currentPage()) return;
  const term = typeof cellTerminal === "function" ? cellTerminal(focusedCell) : null;
  if (!term || !term.id) return;
  if (typeof currentMaximized === "function" && currentMaximized()) { maxHoldFiles(); return; }
  if (dockForcesFull(term.id)) return;
  openDrawer("files", term.id);
}

// The last change before a reload is the one most likely still inside the debounce,
// and a scroll schedules no write of its own: pagehide takes both. Only a page with
// something of its own to say writes, so an idle page cannot overwrite what another
// page of the same browser stored.
if (typeof window !== "undefined" && window.addEventListener) {
  window.addEventListener("pagehide", () => {
    if (!dockLoaded) return;
    dockSyncScroll(dockViewersSid);
    if (dockUnsaved) dockSaveNow();
  });
}

// --- mounting with the dock -----------------------------------------------------

// drawerFilesApply: the drawer state changed from `prev` to `next` (app.js's
// applyDrawer and drawerFollowFocus, after the dirty gate). Leaving the
// session's Files view parks its viewers (`aside`: hides them, kept whole); arriving shows the new session's tabs.
function drawerFilesApply(prev, next, aside) {
  const was = !!prev && prev.open === "files";
  const now = !!next && next.open === "files";
  const moved = !prev || !next || prev.sessionId !== next.sessionId;
  if (was && (!now || moved)) {
    dockParkAll(false, aside); drawerGoReset();
    if (prev.sessionId) drawerChangedFiles.delete(prev.sessionId);
  }
  if (now && (!was || moved)) { drawerPaintChanged(); drawerLoadChanged(next.sessionId); }
  else if (!now) drawerPaintChanged();
  if (was !== now) { // the stored form says whether the dock is open
    dockOpenKept = false;
    dockSaveSoon();
  }
  if (now) dockShow();
  else drawerPaint();
}

// drawerFilesDetach: the viewport crossed into mobile (restoreDrawerNodes). Clean
// viewers are parked like a close; one holding an edit is kept whole, detached, so
// nothing typed is lost (beforeunload still guards it) and the next desktop Files
// drawer for its session puts it back as it was.
function drawerFilesDetach() {
  drawerPaintChanged(); // the dock's dots go; the phone's are its own (mobileFilesSid: the session the Files screen or the focused terminal names)
  dockParkAll(true);
}

// --- agent-changed dots ------------------------------------------------------
// The tree marks the files the agent changed (and the folders above them). The
// list comes from the Activity endpoint's `files` (Task 3: absolute paths as the
// agent wrote them, most recent first), asked when the drawer opens on a session
// and on every tree refresh. The answer is only a hint: any failure leaves the
// tree as it was, with no dot, and a box session whose paths differ from the
// tree's just shows none.

let drawerChangedFiles = new Map(); // session id -> [{path, add, del}]
let drawerChangedSeq = 0;           // a reply is dropped unless it is the newest ask

// mobileFilesSid: the session the phone's Files screen marks changes for (the sheet's Files action, or the terminal the tree
// follows); null after a root is picked by hand, and on the desktop, where the dock names the session.
let mobileFilesSid = null;

// drawerDotsSid: whose changes the tree marks right now (dotsSessionFor), null for none.
function drawerDotsSid() {
  return dotsSessionFor({
    drawerOwns: drawerOwnsFileClicks(),
    drawerSid: drawerState.sessionId,
    mobile: typeof mobileActive === "function" && mobileActive(window.innerWidth),
    mobileSid: mobileFilesSid,
  });
}

// drawerChangedFor: the set of tree paths to mark under `root` for the
// tree's session (null when no session's marks are showing).
function drawerChangedFor(root) {
  const sid = drawerDotsSid();
  return sid ? changedSet(drawerChangedFiles.get(sid), root) : null;
}

// drawerPaintChanged brings the dots on the tree in step with what is known,
// and takes them all off whenever neither the dock nor a phone's session shows the tree's marks.
function drawerPaintChanged() {
  if (typeof ftPaintChanged !== "function") return;
  ftPaintChanged(typeof ftRoot === "function" ? drawerChangedFor(ftRoot()) : null);
}

// mobileFilesSet names the session the phone's tree marks (null: none), repaints from what is known, and asks for the
// session's list.
function mobileFilesSet(sid) {
  mobileFilesSid = sid || null;
  drawerPaintChanged();
  if (mobileFilesSid) drawerLoadChanged(mobileFilesSid);
}

// drawerSetChanged: `files` is the session's changed-file list from an Activity answer (the tree's own load above, or the dock
// watch's poll while the agent works). Remember it and repaint everything that reads it: the tree's session bars, the strip
// and the crumbs ("Edited by"), and the Changes section's session bars and provisional rows.
function drawerSetChanged(sid, files) {
  drawerChangedFiles.set(sid, files);
  drawerPaintChanged();
  dockRender();
  if (typeof dockChangesRender === "function") dockChangesRender();
}

async function drawerLoadChanged(sid) {
  if (!sid) return;
  const seq = ++drawerChangedSeq;
  let files;
  try {
    const res = await fetch("/api/sessions/" + encodeURIComponent(sid) + "/activity?limit=1");
    const body = await accReadReply(res);
    if (body && Array.isArray(body.files)) files = body.files;
  } catch (_) { /* offline: no dots */ }
  // Newer ask, or the tree moved on (another session, closed, a root picked by hand): not for now.
  if (seq !== drawerChangedSeq || drawerDotsSid() !== sid) return;
  if (!files) return; // could not read it: keep what was shown
  drawerSetChanged(sid, files);
}

// --- Go to file… (Ctrl+P) ----------------------------------------------------
// A filename jump at the top of the tree column, over the existing bounded file
// search (goToFileURL). Thin by design (north star): it finds a FILE BY NAME
// under the tree's root and shows it in the viewer; it is not search-in-files.
// The debounce + AbortController are the directory picker's pattern.

const DRAWER_GO_DEBOUNCE_MS = 150, DRAWER_GO_FETCH_MS = 4000;
// The resolver answers within 1.5 s (spec 5.1); a pick waits no longer than that for the other versions of its file.
const DRAWER_GO_DIFFER_MS = 1500;
let drawerGoSeq = 0, drawerGoTimer = null, drawerGoAbort = null, drawerGoChoosing = false;
let drawerGoRows = [], drawerGoActive = -1;

function drawerGoStop() {
  drawerGoSeq++; // a late reply is for a query nobody is waiting on
  if (drawerGoTimer) { clearTimeout(drawerGoTimer); drawerGoTimer = null; }
  if (drawerGoAbort) { drawerGoAbort.abort(); drawerGoAbort = null; }
}

function drawerGoClose() {
  const list = drawerEl("drawer-goto-list");
  const input = drawerEl("drawer-goto-in");
  drawerGoRows = []; drawerGoActive = -1;
  if (list) { list.hidden = true; list.replaceChildren(); }
  if (input) { input.setAttribute("aria-expanded", "false"); input.removeAttribute("aria-activedescendant"); }
}

// drawerGoReset: the query and its list are for one session's tree; leaving it
// (close, another session) drops both.
function drawerGoReset() {
  drawerGoStop();
  drawerGoClose();
  const input = drawerEl("drawer-goto-in");
  if (input) input.value = "";
}

function drawerGoPosition() {
  const input = drawerEl("drawer-goto-in");
  const list = drawerEl("drawer-goto-list");
  if (!input || !list) return;
  const r = input.getBoundingClientRect();
  // The explorer is the dock's right-hand column, so the field sits at the window's right edge: the list is 340px at
  // least, and slides left to stay on screen rather than shrinking to the few pixels that remain beside the field.
  const w = Math.min(Math.max(r.width, 340), window.innerWidth - 16);
  const left = Math.max(8, Math.min(r.left, window.innerWidth - w - 8));
  list.style.left = Math.round(left) + "px";
  list.style.top = Math.round(r.bottom + 2) + "px";
  list.style.width = Math.round(w) + "px";
}

// drawerGoRender: rows are {label, hint, path} (goRows: a resolver row also carries line, col, from, differ); a heading row
// ({heading, label}) and `note` (no rows, or the search failed) are muted lines that are not options, so arrows and Enter
// skip them.
function drawerGoRender(rows, note) {
  const list = drawerEl("drawer-goto-list");
  const input = drawerEl("drawer-goto-in");
  if (!list || !input) return;
  drawerGoRows = rows; drawerGoActive = -1;
  input.removeAttribute("aria-activedescendant");
  const els = rows.map((r, i) => {
    const el = document.createElement("div");
    if (r.heading) {
      el.className = "ft-note";
      el.id = "drawer-goto-opt-" + i;
      el.setAttribute("role", "presentation");
      el.textContent = r.label;
      return el;
    }
    el.className = "ft-opt";
    el.id = "drawer-goto-opt-" + i;
    el.setAttribute("role", "option");
    el.setAttribute("aria-selected", "false");
    el.title = r.path;
    const lab = document.createElement("span");
    lab.textContent = r.label;
    const hint = document.createElement("span");
    hint.className = "hint";
    hint.textContent = r.hint;
    el.append(lab, hint);
    el.onclick = () => drawerGoChoose(i);
    return el;
  });
  if (note) {
    const el = document.createElement("div");
    el.className = "ft-note";
    el.setAttribute("role", "option");
    el.setAttribute("aria-disabled", "true");
    el.textContent = note;
    els.push(el);
  }
  list.replaceChildren(...els);
  // A click on a row must not blur the input first (blur closes the list).
  list.onmousedown = (e) => e.preventDefault();
  drawerGoPosition();
  list.hidden = els.length === 0;
  input.setAttribute("aria-expanded", list.hidden ? "false" : "true");
}

function drawerGoMove(delta) {
  const list = drawerEl("drawer-goto-list");
  const input = drawerEl("drawer-goto-in");
  const n = drawerGoRows.length;
  if (!list || !input || !n) return;
  const was = list.children[drawerGoActive];
  if (was) was.setAttribute("aria-selected", "false");
  const to = goStep(drawerGoRows, drawerGoActive, delta);
  if (to < 0) return;
  drawerGoActive = to;
  const el = list.children[drawerGoActive];
  el.setAttribute("aria-selected", "true");
  input.setAttribute("aria-activedescendant", el.id);
  el.scrollIntoView({ block: "nearest" });
}

// drawerGoChoose opens row `i` through drawerShowFile, as a tab (a preview one: a
// pick is a look, a double-click on the tab keeps it). A resolver row passes what
// the resolver knew (line, from, differ), as a terminal link click does. A fuzzy
// row asks the resolver first for the other checkouts' different versions of its
// file; that ask is bounded and optional: without an answer it opens without them.
async function drawerGoChoose(i) {
  const r = drawerGoRows[i];
  if (!r || !r.path || drawerGoChoosing) return;
  let differ = r.differ;
  if (!r.exact) {
    drawerGoChoosing = true;
    try { differ = await drawerGoDiffer(r.path); } finally { drawerGoChoosing = false; }
    if (drawerGoRows[i] !== r) return; // the list changed or closed while the ask was out: nobody is waiting on this pick
  }
  if (!drawerShowFile(r.path, { line: r.line, col: r.col, from: r.from, differ })) return;
  drawerGoReset();
  const input = drawerEl("drawer-goto-in");
  if (input) input.blur();
}

// drawerGoDiffer: the different versions of file `p` that other checkouts hold (the resolver, asked under p's folder for
// p's name), each with the file's repository-relative path; undefined on any failure.
async function drawerGoDiffer(p) {
  const cut = p.lastIndexOf("/");
  if (cut <= 0) return undefined;
  const ac = new AbortController();
  const timer = setTimeout(() => ac.abort(), DRAWER_GO_DIFFER_MS);
  try {
    const data = await fsResolve(p.slice(0, cut), [p.slice(cut + 1)], true, ac.signal);
    const res = data && Array.isArray(data.results) ? data.results[0] : null;
    const cands = res && Array.isArray(res.candidates) ? res.candidates : [];
    for (const c of cands) {
      if (c && c.path === p) return vpCandOpts(c, false).differ; // same mapping as a terminal link's
    }
  } catch (_) { /* no answer: open without the line */ } finally { clearTimeout(timer); }
  return undefined;
}

async function drawerGoSearch(q, seq) {
  const ac = new AbortController();
  drawerGoAbort = ac;
  const timer = setTimeout(() => ac.abort(), DRAWER_GO_FETCH_MS);
  const root = typeof ftRoot === "function" ? ftRoot() : "";
  // A pasted path or file name is also put to the server's resolver (base = the tree root), in parallel with the fuzzy
  // search, under the same bound. Its failure is not shown: the fuzzy rows stand alone.
  const at = goSplitLine(q);
  const resolve = root && goWantsResolve(q) ? goResolve(root, at.token, ac.signal) : Promise.resolve([]);
  let data = null, failed = false;
  const fuzzy = (async () => {
    try {
      const res = await fetch(goToFileURL(q, root), { signal: ac.signal });
      if (res.ok) data = await res.json();
      else failed = true;
    } catch (_) {
      failed = true; // offline, timed out, or aborted by a newer query (guarded below)
    }
  })();
  const cands = await resolve;
  await fuzzy;
  clearTimeout(timer);
  if (seq !== drawerGoSeq) return;
  drawerGoAbort = null;
  const rows = goRows(cands, failed || !data ? [] : data.results || [], root, at);
  if (!rows.length && (failed || !data)) { drawerGoRender([], "file search unavailable"); return; }
  drawerGoRender(rows, rows.length ? "" : data.truncated ? "no match yet, the index is still filling" : "no matching files");
}

// goResolve: the resolver's candidates for one token under `base`, each marked with the answer's `elsewhere` (goRows); []
// on any failure.
async function goResolve(base, token, signal) {
  try {
    const data = await fsResolve(base, [token], true, signal);
    const res = data && Array.isArray(data.results) ? data.results[0] : null;
    const cands = res && Array.isArray(res.candidates) ? res.candidates : [];
    return cands.filter((c) => !!c).map((c) => Object.assign({}, c, { elsewhere: res.elsewhere === true }));
  } catch (_) {
    return [];
  }
}

function drawerGoInput() {
  const input = drawerEl("drawer-goto-in");
  if (!input) return;
  drawerGoStop();
  // The rows on screen are for the previous text: Enter during the debounce
  // must not open one of them.
  drawerGoRows = []; drawerGoActive = -1;
  input.removeAttribute("aria-activedescendant");
  const q = input.value.trim();
  if (!q) { drawerGoClose(); return; }
  const seq = drawerGoSeq;
  drawerGoTimer = setTimeout(() => { drawerGoTimer = null; drawerGoSearch(q, seq); }, DRAWER_GO_DEBOUNCE_MS);
}

function drawerGoKey(e) {
  const input = e.currentTarget;
  const list = drawerEl("drawer-goto-list");
  const open = !!list && !list.hidden;
  if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    if (!open) return;
    e.preventDefault();
    drawerGoMove(e.key === "ArrowDown" ? 1 : -1);
  } else if (e.key === "Enter") {
    e.preventDefault();
    if (!drawerGoRows.length) return;
    const at = drawerGoActive >= 0 ? drawerGoActive : goStep(drawerGoRows, -1, 1);
    if (at >= 0) drawerGoChoose(at);
  } else if (e.key === "Escape") {
    e.preventDefault();
    e.stopPropagation(); // clears the query; the drawer itself stays
    if (input.value || open) drawerGoReset();
    else input.blur();
  }
}

// drawerGoFocus: Ctrl+P. True when it took the key. Only while the Files
// drawer is open on desktop with a tree to search; anywhere else the browser
// keeps its own Ctrl+P.
function drawerGoFocus() {
  const input = drawerEl("drawer-goto-in");
  if (!input || !drawerOwnsFileClicks()) return false;
  const dr = drawerEl("drawer");
  if (!dr || dr.hidden || dr.dataset.noroot === "1") return false;
  dockTreeReveal(); // a folded explorer opens as its column first: a field that is not on screen cannot take focus
  input.focus();
  input.select();
  return true;
}

function initDrawerGoto() {
  const input = drawerEl("drawer-goto-in");
  if (!input) return;
  input.title = "Go to file (" + shortcutHint("files.goto", IS_MAC) + ")";
  const strip = drawerEl("drawer-strip-goto"); // the folded explorer's own Go to file
  if (strip) strip.title = input.title;
  input.addEventListener("input", drawerGoInput);
  input.addEventListener("keydown", drawerGoKey);
  // Stop first: a debounce or fetch still pending would re-open the list over
  // the viewer after the input has lost focus, and nothing would close it.
  const dismiss = () => { drawerGoStop(); drawerGoClose(); };
  input.addEventListener("blur", dismiss);
  input.addEventListener("focus", () => { if (input.value.trim()) drawerGoInput(); });
  window.addEventListener("resize", dismiss);
  // Ctrl+P goes through the shortcut dispatcher (app.js), which keeps it off a
  // terminal (readline's previous-history), a dialog and a page. drawerGoFocus
  // returns false when there is no tree to search, so the browser keeps its print.
  bindShortcut("files.goto", () => drawerGoFocus());
}

// --- toolbar host -------------------------------------------------------------

// What the dock adds to the shared toolbar: the path as the tree shows it (relative
// to the root: the column is narrow), and the two things a tab needs to hear from
// its viewer. No extra buttons: the old "Open in pane" went with the pane viewers
// (a file lives in the dock now).
const drawerToolbarHost = {
  pathText: (v) => relativeTo(typeof ftRoot === "function" ? ftRoot() : "", v.path),
  // The first edit keeps the tab: a preview tab is the one the next single click replaces, and it must never hold
  // an unsaved buffer.
  onEditStart: (v) => dockPinViewer(v),
  // The buffer turned dirty or clean: the tab's dot.
  onDirtyChange: () => dockRender(),
  // The conflict bar's "<session> changed <file>": the session the dock shows.
  sessionName: () => (typeof drawerSessionName === "function" ? drawerSessionName(drawerState.sessionId) : ""),
  // The session whose scope (Uncommitted or Branch) the editor's diff against git follows.
  sessionId: () => drawerState.sessionId || null,
  // The deleted bar's Close: the tab's own close, which asks first when the buffer holds an edit.
  closeTab: (v) => {
    const key = dockKeyOf(v);
    if (key !== null) dockCloseTab(key);
  },
};

// drawerPaint brings the column and the dataset flags in step with the viewer.
// Cheap and idempotent: it runs on every viewer update (`fromViewer`: the viewer
// has just repainted its own toolbar) and when the session list or the tree root
// moves, which change the path label.
function drawerPaint(fromViewer) {
  const dr = drawerEl("drawer");
  if (!dr) return;
  const sess = drawerState.sessionId ? (lastSessions || []).find((x) => x.id === drawerState.sessionId) : null;
  // A box session's tree shows only its workspace: the root picker goes.
  // (Repainted on every session poll: at a boot restore the list arrives
  // after the drawer has opened.)
  dr.dataset.box = sess && sess.runtime === TIER_BOX ? "1" : "";
  // A workspace the fs API refuses is never a root (S1), so instead of the
  // tree some other place would leave there, the column says so. The verdict
  // also reads the resolved spelling: a folder typed through a link (macOS /tmp)
  // whose root was stored resolved is browsable.
  const where = drawerSessionWhere(drawerState.sessionId);
  const blocked = drawerState.open === "files" &&
    drawerTreeBlocked(drawerState.sessionId, where.cwd, typeof rootableCwd === "function" && rootableCwd(where.cwd, undefined, where.resolved));
  // With no folder known the tree would be some other place's: not listed yet, it waits; listed without one, it says so.
  const homeless = drawerState.open === "files" && !!drawerState.sessionId && !where.cwd;
  const waits = homeless && drawerTreeWaits(drawerState.sessionId, where.cwd, !!sess);
  dr.dataset.noroot = blocked || homeless ? "1" : "";
  const note = drawerEl("drawer-tnote");
  if (note) note.textContent = waits ? "Loading…" : homeless ? "This session's folder isn't known." : "This session's workspace can't be browsed here.";
  const active = dockStateOf(drawerState.sessionId).active;
  const v = drawerState.open === "files" && dockViewersSid === drawerState.sessionId && active ? dockViewers.get(active) || null : null;
  if (v && fromViewer !== true) v.toolbarApi.paint();
  const host = drawerEl("drawer-vhost");
  if (host) host.hidden = !v;
  dockLayoutSync();
  dockRender();
  // The Changes section follows the session and the box flag set above, and asks for what a dock that has just opened lacks.
  if (typeof dockChangesRefresh === "function") dockChangesRefresh();
  // Full mode's agent strip reads the same session and list, and polls only for the session on screen.
  if (typeof dockAgentSync === "function") dockAgentSync();
  // So does the live change watch: it polls only while the dock is open on a session that reads "working" (a close lands here too).
  if (typeof dockWatchSync === "function") dockWatchSync();
  // And the poll of the file on screen (editorsync.js): while the dock is on screen, whatever the session is doing.
  if (typeof editorSyncSync === "function") editorSyncSync();
  // And the All changes tab's section editors: made while the dock is on screen, none once it is not (reviewall.js).
  if (typeof reviewAllSync === "function") reviewAllSync();
  // And Follow agent listens to the session the dock shows, when it is on for it (editorfollow.js).
  if (typeof editorFollowSync === "function") editorFollowSync();
  // And the tree shows the open file (dockreveal.js): every way the active tab changes ends here.
  if (typeof dockRevealSync === "function") dockRevealSync();
}

initDrawerGoto();
