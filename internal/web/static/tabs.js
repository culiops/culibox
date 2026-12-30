"use strict";

// Layout model: cells are grid windows. Opening a session auto-splits a new
// window (grow 1→2→3→4, capped at `cap`); beyond the cap it stacks as a tab.
// Opening a file always tabs into the focused cell. ⛶ maximizes one cell, or one half of it (its
// agent, or the shell docked with it): see "maximize" below.
let cells = [];
// INVARIANT. The focus ring is painted by whoever last touched the model:
// every path that assigns focusedCell must end in setFocusedCell (which toggles
// the class itself) or in renderGrid (whose renderBar sweep toggles it). Several
// places assign it directly (removeCell, applyCap, ensureFirstCell, applyPlan),
// and each is safe only because it renders afterwards. Deliberately NOT routed
// through setFocusedCell: that would fire syncFocusedTree and a layout save from
// inside those mutations. Assign directly if you must, then render.
//
// Every assignment — direct or via setFocusedCell — funnels through
// setFocusedCellRaw below so the status line's cwd field never goes stale. That
// funnel is intentionally the ONLY thing it adds: it must stay side-effect-free
// (no syncFocusedTree, no scheduleSaveLayout) or the invariant above breaks.
//
// SECOND INVARIANT. Every mutation that can change the focused cell OR its
// active tab ends in syncFocusedTree(), at its TAIL, after the render. The tree
// used to follow the *event* of focus changing rather than the *state* of what
// the focused pane shows, so removeCell / closeTab / applyCap left it rooted at
// a directory nobody was looking at — and setFocusedCell's equality guard then
// swallowed every click that would have fixed it.
// internal/web/jstest/tree-follows-focus.test.js pins this at the source level;
// if you add a mutation, it will tell you.
//
// The sync follows the focused TAB: syncFocusedTree() reads focusedTab() and
// hands it to treeFollowTarget(), so a terminal follows its cwd and a cell
// showing a file follows that file's directory. The tree holds its last root
// only when treeFollowTarget returns null — an unresolved cwd, a relative path,
// or a directory outside $HOME, which the server refuses to list anyway.
//
// It used to read focusedTerminal(), which is null whenever the active tab is a
// viewer; that left the tree showing project Y while the focused pane displayed
// a file from project X.
let focusedCell = null;

// setFocusedCellRaw is the sole place `focusedCell` is written. Direct-assignment
// call sites (removeCell, applyCap, ensureFirstCell, applyPlan) route through
// this instead of `focusedCell = x` so a future assignment site can't forget to
// keep the status line current — but it does none of setFocusedCell's other
// work, so it stays safe to call from inside a mutation that renders afterwards.
function setFocusedCellRaw(cell) {
  focusedCell = cell;
  if (typeof updateStatusLine === "function") updateStatusLine();
}
let cap = 4; // max windows before opens stack as tabs (the 1/2/4 buttons set it)
// The one sentence for hitting the cap (F80). The toasts used to word it three ways;
// what the app did about it (stacked as a tab, left the tab, kept the shell docked)
// is visible on screen, so the message only has to say why.
const PANE_LIMIT_MSG = "Pane limit reached.";
let maximized = null;
// What is remembered of the maximized cell: which half fills it and what Restore brings back (halfmax.js has the shape).
// Only maxStart, maxEnd, maxClear, maxRestore, halfBack, maxReturn and the two Files calls beside them write it, always with `maximized`.
let maxInfo = null;
// Below this width a pane's desktop header keeps dot + name + one chip (D9): the
// meta `haiku-4.5 · ctx 35% · $3.12` (F14) needs the room the tabs and Files take.
const NARROW_PANE_PX = 640;

// `restoring` is what protects the stored snapshot during boot: every layout call
// boot makes (applyCap(4) and friends) would otherwise write an empty grid over it
// before the restore has read it. bootLayout is captured at script-evaluation time
// as well, so the snapshot in hand can never depend on when the flag is cleared.
const bootLayout = typeof readLayout === "function" ? readLayout() : null;
let restoring = true;
let saveTimer = null;
// gaveUp latches when boot could not read the live session list twice over
// (endRestore(false), from app.js's restoreBoot). Such a page-load never
// restored anything, so its grid is the empty one applyCap(4) built, and
// serializing THAT yields null — which would REMOVE the user's real snapshot.
//
// It suppresses only the null write, not every write: once the user has opened
// something by hand the grid is theirs and is worth storing, whatever boot did
// or did not learn. Latching writes off for the whole page-load would silently
// discard hours of layout after one transient blip at boot.
let gaveUp = false;
// unsaved = this page-load holds a change it has not written yet. pagehide
// consults it so an idle tab that has nothing new to say cannot overwrite the
// snapshot a DIFFERENT, still-open tab wrote. Scrolling a file sets it directly:
// it changes what must be stored but is not a layout change, so unlike every
// other edit it schedules no write of its own.
let unsaved = false;
function markLayoutUnsaved() { unsaved = true; }

// scheduleSaveLayout debounces the write: applyCap collapses several cells in one
// loop, and one user action should cost one write, not one per step.
function scheduleSaveLayout() {
  if (restoring) return;
  unsaved = true;
  if (saveTimer) return;
  saveTimer = setTimeout(saveLayoutNow, 200);
}

function saveLayoutNow() {
  if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
  if (restoring || typeof writeLayout !== "function") return;
  const snapshot = serializeLayout({ cells, focused: focusedCell, maximized, max: maxInfo, cap });
  // A boot that never learned the session list may not DELETE the snapshot: its
  // empty grid says nothing about what the user had. It may still write a real
  // one — see gaveUp.
  if (gaveUp && !snapshot) return;
  writeLayout(snapshot);
  unsaved = false;
}

// Flush on unload: the last change before a reload is exactly the one the
// restore needs, and it is the one most likely to still be inside the debounce.
// pagehide (not unload) is the event that also fires for the bfcache path.
//
// Gated on `unsaved`, not on `saveTimer`. The timer alone was too narrow —
// scrolling a file changes what must be stored but schedules no write, so a
// scroll-only visit persisted nothing. Flushing UNCONDITIONALLY is too wide in
// the other direction: a tab left open since morning would, on being closed,
// serialize its own stale grid over the layout another live tab had just
// written. `unsaved` restores the property that made the old guard right — a
// page with nothing new to say writes nothing — while covering scroll.
window.addEventListener("pagehide", () => { if (unsaved) saveLayoutNow(); });

// --- shell docks: one state per parent session (#431; shelldock.js) ----------
// shellDocks maps a parent session's id to its dock state ({placement, ratio,
// active, hidden, ids, closed}). It is page-wide, not per pane: a pane draws the
// state of the session in its front tab (Cell.dock), so a shell is never drawn
// under another session and side and size follow the session through every
// move, close and reload. Browser only, under its own key: a write replaces just
// the sessions this page changed (shellDocksText), so two pages of the origin
// never undo each other's settings for different sessions.
let shellDocks = new Map();
const shellDocksDirty = new Set();
let shellDocksLoaded = false; // nothing is written before shellDocksRestore has read what is stored
let shellDocksTimer = null;

function shellDockOf(pid) {
  return (pid && shellDocks.get(pid)) || null;
}

// shellDockPut records a session's new state (null forgets it) and schedules one
// write. A state equal to the one held is no change and writes nothing.
function shellDockPut(pid, st) {
  if (!pid) return;
  const was = shellDocks.get(pid);
  if (st ? was && JSON.stringify(st) === JSON.stringify(was) : !was) return;
  if (st) shellDocks.set(pid, st); else shellDocks.delete(pid);
  shellDocksDirty.add(pid);
  shellDocksSaveSoon();
}

function shellDocksSaveSoon() {
  if (shellDocksLoaded && !shellDocksTimer && shellDocksDirty.size) shellDocksTimer = setTimeout(shellDocksSaveNow, 200);
}

function shellDocksSaveNow() {
  if (shellDocksTimer) { clearTimeout(shellDocksTimer); shellDocksTimer = null; }
  if (!shellDocksLoaded || !shellDocksDirty.size) return;
  writeShellDocks(shellDocksText(readShellDocks(), shellDocks, shellDocksDirty));
  if (typeof seatSaved === "function") seatSaved(shellDocksDirty);
  shellDocksDirty.clear();
}

// shellDocksRestore reads the stored states once the session list is known
// (restoreBoot, before restoreLayout): parseShellDocks drops what belongs to a
// session that is gone, and that prune is this page's change to write. A state
// the page already holds (set before the list came in) is kept. A boot that gave
// up on the list never calls this, so it never writes.
function shellDocksRestore(sessions) {
  const raw = readShellDocks();
  const stored = storedKeptMap(raw);
  const parsed = parseShellDocks(raw, sessions);
  for (const pid of Object.keys(stored)) {
    if (!parsed.has(pid) || JSON.stringify(parsed.get(pid)) !== JSON.stringify(stored[pid])) shellDocksDirty.add(pid);
  }
  for (const [pid, st] of parsed) if (!shellDocks.has(pid)) shellDocks.set(pid, st);
  shellDocksLoaded = true;
  shellDocksSaveSoon();
}

// shellDocksTook: session `from`, a parent or one of the shells, goes on as `to` (sessionseat.js, which has moved what is stored).
function shellDocksTook(from, to) {
  for (const [pid, st] of shellDocks) shellDocks.set(pid, seatDockTook(st, from, to));
  seatMoveMap(shellDocks, from, to);
  seatDirtyTook(shellDocksDirty, from, to, SHELL_DOCKS_KEY);
  shellDocksSaveSoon();
}

window.addEventListener("pagehide", () => { if (shellDocksDirty.size) shellDocksSaveNow(); });

// --- a session that goes on under a new id (sessionseat.js, #495) -------------
// tabsTook renames, for each move; tabsTookShow then draws the panes once, connects the tabs to the new sessions and closes the ones that
// have none: `gone` when the number is another session's now, or the new session has a tab of its own on this page already.
let tabsTaken = { on: [], gone: [] };

function tabsTook(from, to, s) {
  if (restoring) seatLayoutTook(bootLayout, from, to); // read before the list was here
  shellDocksTook(from, to);
  if (maxInfo) for (const f of [maxInfo.files, maxInfo.pane && maxInfo.pane.files]) drawerRefTook(f, from, to);
  const tab = terminalTabFor(from);
  const on = !!tab && !!to && !terminalTabFor(to);
  for (const c of cells) {
    if (!to) break;
    for (const t of c.dockTabs.values()) if (t._dockOf === from) t._dockOf = to;
    for (const t of c.tabs) if (t.kind === "viewer" && t.box === from) Object.assign(t, { box: to, id: "view:box:" + to + ":" + t.path }); // viewer-tab.js
    if (on && c.dockTabFor(from) === tab) c.dockTabs = new Map([...c.dockTabs].map(([id, t]) => [t === tab ? to : id, t]));
  }
  if (on) { tab.take(to, s, typeof stoppedAskedHere === "function" && stoppedAskedHere(s)); tab._kept = true; }
  if (tab) (on ? tabsTaken.on : tabsTaken.gone).push(tab);
}

// tabsRetake: `ns` is the answer to a Restart or a Resume that was pressed on this page, and the list is here. Another page may have been
// faster, and the tabs of `ns` and of the shells that came back with it gave way (terminal-tab.js take): they are this page's. A shell that
// ran before `ns` did was not started here, and stays where it is.
function tabsRetake(ns) {
  if (!ns || !ns.seat) return;
  for (const s of lastSessions || []) {
    const mine = !!s && (s.id === ns.id || (s.parent_seat === ns.seat && Date.parse(s.created) >= Date.parse(ns.created)));
    const tab = mine ? terminalTabFor(s.id) : null;
    if (tab && tab.elsewhere) tab.retryNow();
  }
}

function tabsTookShow() {
  const { on, gone } = tabsTaken;
  tabsTaken = { on: [], gone: [] };
  if (on.length || gone.length) keysStay(() => layoutStands(() => tabsShowTaken(on, gone)));
  keptAsk();
}

function tabsShowTaken(on, gone) {
  for (const tab of gone) {
    const c = cells.find((x) => x.tabs.includes(tab) || x.dockTabFor(tab.id) === tab);
    if (c && c.tabs.includes(tab)) c.closeTab(tab); else if (c) c.removeShell(tab.id);
  }
  for (const tab of on) tab.goOn();
  for (const c of cells) {
    if (![...c.tabs, ...c.dockTabs.values()].some((t) => on.includes(t))) continue;
    c.renderBar();
    c._syncView();
    c.syncDockBar();
    c.syncShells();
  }
  if (!on.length) return;
  syncFocusedTree();
  renderSteerRail();
  if (typeof syncSelectedRow === "function") syncSelectedRow();
}

// layoutStands: what `fn` draws is no change of the person's, so it is no reason to store the grid or the open files: the page may lie
// behind another one of the browser (`unsaved`, above).
function layoutStands(fn) {
  const had = unsaved, armed = saveTimer;
  if (typeof dockStands === "function") dockStands(fn); else fn();
  if (!armed && saveTimer) { clearTimeout(saveTimer); saveTimer = null; } // what was there to store without a timer (a scroll) waits for pagehide, as before
  if (!had) unsaved = false;
}

// keysStay: `fn` draws panes again for something nobody pressed. An element that is moved in the page loses the keyboard, and what the
// person types next would go nowhere: it is given back to where it was, unless `fn` gave it to something else.
function keysStay(fn) {
  const at = document.activeElement;
  fn();
  if (at && at !== document.activeElement && (!document.activeElement || document.activeElement === document.body) && at.isConnected) at.focus({ preventScroll: true });
}

// keptAsk: a session that came back as it was left (started again, or by a page load) asks its first question: what it came back with gives
// way, so the answer buttons are on screen: its shell's half, its view, Files in Full mode over it, and another pane that a page load
// maximized while this one was stopped (maxRestore). Runs on every list. Only the first one: what the person makes after it stays. A page
// that is not the one in use stores none of it.
function keptAsk() {
  for (const c of cells) for (const t of c.tabs) if (t._kept === "late" && !tabWaits(t)) t._kept = false; // answered elsewhere
  const asks = cells.filter((c) => c.activeTab && c.activeTab._kept && tabWaits(c.activeTab));
  if (!asks.length) return;
  const give = () => {
    for (const c of asks) {
      // A forced Full closes, so not under someone's hands: this stays to be done until the keyboard leaves it.
      const dr = document.getElementById("drawer");
      const typing = c === focusedCell && !!dr && dr.dataset.forced === "1" && filesHasKeys();
      c.activeTab._kept = typing && "late";
      if (halfOf(c) === "shell") maxEnd();
      else if (maximized && maximized !== c && c.activeTab._under) maxEnd(true);
      if (!typing) filesOff(c, c.activeTab.id);
      if (c.view === "terminal") continue;
      c.view = "terminal"; // not setView: that gives the terminal the keyboard
      c.renderBar();
      c._syncView();
    }
  };
  keysStay(() => { if (document.hidden || !document.hasFocus()) layoutStands(give); else give(); });
}

// gridCols → columns/rows the grid uses, derived from the live cell count.
function gridCols() { return Math.min(Math.max(cells.length, 1), 4); }

class Cell {
  constructor() {
    this.tabs = [];
    this.activeTab = null;
    this.el = document.createElement("div");
    this.el.className = "cell";
    this.bar = document.createElement("div");
    this.bar.className = "cell-bar";
    this.body = document.createElement("div");
    this.body.className = "cell-body";
    this.el.append(this.bar, this.body);
    // Registered BEFORE the focus listener below, so it sees focus as it was
    // when the press began. The desktop header's Files/Access tabs need that:
    // a press on an unfocused pane moves focus first, the open drawer follows
    // focus to this pane's session, and only then does the click land, which
    // would read "already open here" and close it. See headerDrawerPress.
    this.el.addEventListener("mousedown", () => { this._pressFocused = focusedCell === this; }, true);
    // Which half of the pane the press landed in, the dock or the rest: see
    // focusedShell. Before setFocusedCell, so a focus move already sees it.
    this.el.addEventListener("mousedown", (e) => this._noteDockFocus(e.target), true);
    this.el.addEventListener("mousedown", () => this._press(), true);
    this.el.addEventListener("click", () => drawerBackLate()); // the press is over: Files may move what is under the pointer
    // Desktop header narrow rule (D9): below NARROW_PANE_PX the header keeps
    // one chip. A ResizeObserver, not a media query: a pane narrows with the
    // layout (1/2/4, sidebar, window) and only the cell knows its own width.
    // It re-renders only when the verdict flips, so a drag costs nothing per
    // pixel. dispose() disconnects it.
    this._narrow = false;
    this._ro = null;
    if (typeof ResizeObserver === "function") {
      this._ro = new ResizeObserver((entries) => {
        const w = entries.length ? entries[entries.length - 1].contentRect.width : 0;
        if (!w) return; // detached (another pane is maximized): keep the last verdict
        const narrow = w < NARROW_PANE_PX;
        if (narrow === this._narrow) return;
        this._narrow = narrow;
        if (!(typeof mobileActive === "function" && mobileActive(window.innerWidth))) this.renderBar();
      });
      this._ro.observe(this.el);
    }
    // The header's meta wraps in whole units (desktop.css); the ones that no longer fit are
    // clipped, and fitPaneMeta takes them out of the tab order and the accessibility tree. This
    // observes the current meta (renderHeader re-points it at every rebuild), so a width change
    // that moves a unit re-runs the fit. dispose() disconnects it.
    this._metaRo = typeof ResizeObserver === "function" ? new ResizeObserver(() => {
      const meta = this.bar.querySelector(".ph-meta");
      if (meta) fitPaneMeta(meta);
    }) : null;
    // Explicit so the sentinel is deliberate, not an implicit `undefined`
    // that syncNeeds' first call happens to treat correctly.
    this._needsKey = "";
    this._strip = null;
    // The write-access banner under the header (elevbanner.js), null with no window open
    // and always null on a phone. Sits right after .cell-bar, so ahead of the ask strip.
    this._elev = null;
    // Companion-shell dock (spec 5.5): shells docked below or right of their
    // parent session. The dock belongs to that session, not to this pane (#431):
    // `dock` (a getter, below) is the state of the session in the front tab.
    // dockTabs holds the live TerminalTab of every shell docked under any parent
    // that is a tab here. A docked shell is attached HERE and nowhere else: never
    // also in this.tabs, never in another cell (dockShell moves, it never
    // re-attaches).
    this.dockTabs = new Map();
    this._dockFocus = false;  // the last press in this pane landed in the dock
    this._dockEl = null;
    this._dockBarKey = "";
    this._halfEl = null;      // the strip that stands in for the hidden half (syncHalf), once made
    this._halfDrawn = null;   // the half renderBody drew last: null, "agent" or "shell"
    this._shKey = "";         // the shell button the header was drawn with (syncShells)
    this._shEls = null;       // its Shells form, once made: {words, count, arrow}
    this._hdrDock = false;    // the header was drawn beside a visible dock: ⛶ then means the agent's half
    // Pane view (spec 5.7, 5.8; paneview.js): "terminal", or Activity / Access
    // of the pane's agent drawn in div.pane-view over the agent's half of the
    // body. Page-local: never in the layout snapshot. See setView.
    this.view = "terminal";
    this._viewHost = null;
    this._viewHandle = null; // the renderer's {update, dispose}
    this._viewKey = "";      // kind + session the host was filled for
    this._viewTop = 0;       // where the view is read, and
    this._viewBack = null;   // where it is being put back at, until it is there or the user moves in it (_viewTo)
    // A view covers the agent's terminal but leaves it attached and sized.
    // desktop.css hides it (visibility), which also keeps its textarea from
    // taking focus; should anything under the host still take it (a reconnect,
    // onShow), keys typed into Activity would reach the agent unseen, so it is
    // handed to the host. The dock is not covered.
    this.body.addEventListener("focusin", (e) => {
      const h = this._viewHost;
      if (this.view === "terminal" || !h || !h.isConnected || h.contains(e.target)) return;
      if (this._halfEl && this._halfEl.contains(e.target)) return;
      if (this._dockEl && this._dockEl.contains(e.target)) return;
      if (e.target && typeof e.target.blur === "function") e.target.blur();
      h.focus({ preventScroll: true });
    });
    this.renderBar();
    this.renderBody();
  }

  // _press: a press in this pane, which is on screen, gives it the keyboard. The Files dock follows it, but not in Full mode: that
  // would cover what was pressed.
  _press() {
    const t = cellTerminal(this);
    if (t && typeof dockFullForget === "function") dockFullForget(t.id);
    setFocusedCell(this);
  }

  // pick: a click on one of the pane's tabs, in its strip or in a menu.
  pick(tab) {
    setFocusedCell(this);
    this.activate(tab);
    drawerBackLate(true);
  }

  addTab(tab, opts) {
    tab.onUpdate = () => this.renderBar();
    this.tabs.push(tab);
    this.activate(tab, opts);
    scheduleSaveLayout();
  }

  // activate brings a tab of this pane to the front. Coming back to a session shows it as it was left: its view (Activity, Access) and
  // the half that filled the pane (halfBack). Asking for the one that is in front already asks for its terminal.
  // opts.agent: the agent's terminal must be on screen, however it was left (openTerminal). So it must when the agent waits for an answer.
  // opts.back: the tab was in front, of a pane that had not the focus: this comes back to it too.
  activate(tab, opts) {
    const agent = !!(opts && opts.agent) || tabWaits(tab);
    const back = this.activeTab !== tab || !!(opts && opts.back);
    let files = null;
    if (this.activeTab !== tab) {
      viewPark(this);
      files = halfPark(this);
    } else if (halfOf(this) === "shell") maxEnd(); // the agent while its shell fills the pane: what was asked for must be on screen
    if (tab && tab.kind === "terminal") this._lastTerm = tab; // see cellTerminal
    this._dockFocus = false; // showing a pane tab is asking for it, not the dock
    // The strip's Open terminal and the Terminal tab land here too: no view over what they ask for. openPaneView sets its view after this.
    const viewWas = this.view;
    if (this.activeTab === tab) {
      if (agent || !back) this.view = "terminal";
      if (viewWas !== this.view) this.renderBar();
      this.renderBody();
      this._focusShown();
    } else {
      if (this.activeTab) this.activeTab.onHide?.();
      this.activeTab = tab;
      if (files) drawerBack(files); // only now: Files asks about an unsaved edit unless the edit's own session is in front
      const left = viewLeft(tab);
      this.view = agent ? "terminal" : left;
      if (tab && this.view === "terminal") tab._viewTop = 0;
      if (halfBack(this, agent)) maxPaint(this);
      else {
        this.renderBar();
        this.renderBody();
      }
      this._focusShown();
    }
    if (this === focusedCell) { syncFocusedTree(); renderSteerRail(); } // tree and rail follow the focused tab
    if (agent || (tab && tab.kind === "terminal" && shellParentId(tab.id))) filesOff(this, tab.id);
    if (typeof syncSelectedRow === "function") syncSelectedRow();
    if (typeof attnChipSync === "function") attnChipSync(true); // a pane now shows another session
    if (typeof seenLooked === "function") seenLooked(); // and it counts as looked at (rowseen.js)
    scheduleSaveLayout();
  }

  closeTab(tab) {
    const i = this.tabs.indexOf(tab);
    if (i < 0) return;
    const half = this.activeTab === tab && !!halfOf(this);
    halfForget(tab);
    this.tabs.splice(i, 1);
    if (this._lastTerm === tab) this._lastTerm = null;
    tab.dispose?.();
    // A dock hangs off its parent's tab: with that tab closed, its shells' views
    // close too (the shells keep running, and the session keeps its dock state for
    // the next time it opens).
    this._dropOrphanShells();
    if (this.tabs.length === 0 && cells.length > 1) { removeCell(this); return; } // reflow: drop the emptied window
    if (this.activeTab === tab) {
      this.activeTab = this.tabs[Math.min(i, this.tabs.length - 1)] || null;
      this._nextFront(half);
    }
    this.renderBar();
    this.renderBody();
    refreshSessions();
    scheduleSaveLayout();
    // The active tab changed without going through activate(), so if this cell
    // holds focus the tree is still rooted at the session whose tab just closed.
    // Gated like activate() for the same reason: an unfocused cell's close says
    // nothing about where the tree belongs.
    if (this === focusedCell) { syncFocusedTree(); renderSteerRail(); }
    // The desktop drawer may name this very session even from an unfocused pane
    // (Open files here); it must not keep naming a closed one. (The focused case
    // is already covered: syncFocusedTree ends in drawerFollowFocus.)
    if (typeof drawerTabClosed === "function") drawerTabClosed(tab.id);
  }

  // _nextFront: the tab in front is gone and its neighbour has taken its place (activeTab), as its own session was left. `half`: one
  // half of the one that is gone filled the pane, which ends with it. It is not given the keyboard: a session can end seconds after it
  // was told to, and what was typed at it would go to this one, and run if it is a shell.
  _nextFront(half) {
    this.view = viewLeft(this.activeTab);
    if (half && maxInfo && maxInfo.half) maxEnd();
    if (halfBack(this, false, filesHasKeys())) maxPaint(this);
  }

  // detachTab takes a tab OUT of this cell without ending it: same bookkeeping
  // as closeTab, minus tab.dispose(). Moving a terminal tab between panes must
  // NOT dispose it — dispose tears down the socket, and a session admits one
  // subscriber, so a "move" that closed and reopened would evict itself.
  // The emptied-cell case routes through the same removeCell closeTab uses, so
  // a move can never leave a stray empty pane behind.
  detachTab(tab) {
    const i = this.tabs.indexOf(tab);
    if (i < 0) return;
    const half = this.activeTab === tab && !!halfOf(this);
    halfForget(tab);
    this.tabs.splice(i, 1);
    if (this._lastTerm === tab) this._lastTerm = null;
    // Same rule as closeTab: the parent gone, its shells' views go. A caller that
    // wants them to follow the tab (moveToOwnPane) moves them first.
    this._dropOrphanShells();
    if (this.tabs.length === 0 && cells.length > 1) { removeCell(this); return; } // reflow: drop the emptied window
    if (this.activeTab === tab) {
      this.activeTab = this.tabs[Math.min(i, this.tabs.length - 1)] || null;
      this._nextFront(half);
    }
    this.renderBar();
    this.renderBody();
    scheduleSaveLayout();
    if (this === focusedCell) { syncFocusedTree(); renderSteerRail(); }
  }

  renderBody() {
    let main;
    if (this.activeTab) {
      main = this.activeTab.el;
    } else {
      main = document.createElement("div");
      main.className = "cell-empty";
      main.textContent = "Click a session or a file to open it here";
    }
    // [main | dock]: the dock follows the pane's own tab in the body, which
    // desktop.css stacks ("below") or sets side by side ("right"). Its splitter
    // rides inside it, so the one rule `.dock { display: none }` in app.css
    // leaves a mobile body exactly what it was: the tab alone.
    // Only the front tab's session's dock: a shell is never drawn under another.
    // With one half maximized the other is out of the document, as a hidden dock
    // or a background tab is (socket open, no box, so never refitted), and a strip
    // stands where it was: on top for the agent, at the bottom for the shell.
    const d = this.dock;
    const shell = this._dockShell();
    const half = halfOf(this);
    const both = !!shell && !half;
    this._halfDrawn = half;
    this.body.classList.toggle("dock-below", both && d.placement === "below");
    this.body.classList.toggle("dock-right", both && d.placement === "right");
    if (both) this.body.style.setProperty("--dock-ratio", String(d.ratio));
    else this.body.style.removeProperty("--dock-ratio");
    if (shell && half !== "agent") this._renderDock(shell);
    if (both) this.body.replaceChildren(main, this._dockEl);
    else if (half === "agent") this.body.replaceChildren(main, this._halfStrip());
    else if (half === "shell") this.body.replaceChildren(this._halfStrip(), this._dockEl);
    else this.body.replaceChildren(main);
    this.syncHalf();
    // replaceChildren took the view host out with the rest: put it back (or
    // drop it, if the pane lost what it described).
    this._syncView();
    // The element just lost and regained its layout box, so anything inside it
    // that scrolls is back at the top: let the tab put its position back.
    if (half !== "shell") this.activeTab?.onAttach?.();
    // The dock came or went: the header's ⛶ now means the other thing.
    if (this.tabs.length && !!shell !== this._hdrDock) this.renderBar();
    this.syncShells(); // and so did what its shell button is about
    // The dock of a maximized half was hidden, closed or moved out: there are no two halves left to choose from.
    if (maxInfo && maxInfo.half && !shell && currentMaximized() === this) maxEnd();
  }

  // _halfStrip → the button that stands in for the hidden half, made once: a poll repaints its words and never replaces it, so a
  // press is never eaten.
  _halfStrip() {
    if (!this._halfEl) {
      const b = document.createElement("button");
      b.type = "button";
      const dot = document.createElement("span"); // the agent's state, as its header has it
      const icon = document.createElement("span"); // the shell's glyph
      icon.className = "hs-i";
      icon.append(uiIcon(ICON_LOCKED.shell, { size: 14 }));
      const t = document.createElement("span");
      t.className = "hs-t";
      const act = document.createElement("span");
      act.className = "hs-a";
      act.textContent = "Show both";
      b.append(dot, icon, t, act);
      b.onclick = (e) => { e.stopPropagation(); toggleHalf(this, halfOf(this)); };
      this._halfEl = b;
      this._halfText = t;
      this._halfDot = dot;
      this._halfIcon = icon;
    }
    return this._halfEl;
  }

  // syncHalf brings what depends on the hidden half up to date: the strip's words and colour (halfmax.js), and, while the
  // agent is the hidden one, its header and its ask strip, which are not drawn. The ask strip is only hidden: a half-typed
  // reply is there again after Show both. The write banner is not touched: it is drawn over either half.
  syncHalf() {
    const half = halfOf(this);
    if (this._strip) this._strip.hidden = half === "shell";
    if (!half || !this._halfEl) return;
    const list = lastSessions || [];
    const find = (id) => list.find((x) => x && x.id === id) || null;
    let m;
    if (half === "shell") {
      this.bar.hidden = true;
      m = agentStripModel(find(this.activeTab.id), this.activeTab.title());
    } else {
      const sh = this._dockShell();
      const s = find(sh.id);
      m = shellStripModel(s ? shellLabel(s, list) : sh.name, s, sh.status());
    }
    this._halfEl.className = half === "shell" ? (m.need ? "halfstrip top need" : "halfstrip top") : "halfstrip";
    this._halfDot.hidden = half !== "shell";
    this._halfIcon.hidden = half === "shell";
    if (m.dot) this._halfDot.className = m.dot;
    if (this._halfText.textContent !== m.text) {
      this._halfText.textContent = m.text;
      this._halfEl.title = m.text; // the whole of an ask that is cut
    }
  }

  // _focusShown: the keyboard goes to what the pane shows (a half was maximized or restored): the shell that has it, the
  // agent's view, or the agent.
  _focusShown() {
    const sh = this.focusedShell();
    if (sh) sh.onShow?.();
    else if (this.view !== "terminal" && this._viewHost) this._viewHost.focus({ preventScroll: true });
    else this.activeTab?.onShow?.();
  }

  // --- pane views: Activity / Access (spec 5.7, 5.8) -------------------------
  // The API the view contents build on: setView(kind), toggleView(kind),
  // updateView() (per poll), and paneViewRenderers (paneview.js) for what fills
  // the host. A view always describes cellTerminal(this), the pane's agent,
  // never a shell docked beside it. Desktop only: mobile is always Terminal.

  // setView shows `kind` ("terminal", "activity", "access"). A pane with no
  // terminal tab, or a mobile viewport, has only Terminal.
  setView(kind) {
    const mobile = typeof mobileActive === "function" && mobileActive(window.innerWidth);
    let next = paneViewKind(kind);
    if (mobile || !cellTerminal(this)) next = "terminal";
    if (next !== "terminal" && halfOf(this) === "shell") maxEnd(); // a view is the agent's half
    if (next === this.view) { this._syncView(); return; }
    const was = this.view;
    this.view = next;
    this.renderBar(); // the header's .on
    this._syncView();
    if (next !== "terminal") {
      // Off the terminal's textarea and onto the view, so keys stop reaching
      // the agent (see the focusin guard in the constructor).
      if (this._viewHost && this === focusedCell) this._viewHost.focus({ preventScroll: true });
    } else if (was !== "terminal" && this === focusedCell && this.activeTab && this.activeTab.kind === "terminal") {
      this.activeTab.onShow?.(); // back on Terminal: the keyboard goes with it
    }
  }

  // toggleView: a header tab's press (paneViewFor owns the rule).
  toggleView(kind) {
    // The agent's half is hidden, or the pane is behind Files in Full mode: its view is on screen for nobody, so the press opens it,
    // never closes it.
    const term = cellTerminal(this);
    if (halfOf(this) === "shell" || (term && filesOff(this, term.id))) {
      if (halfOf(this) === "shell") maxEnd();
      if (this.view === kind && this._viewHost) this._viewHost.focus({ preventScroll: true });
      this.setView(kind);
      return;
    }
    this.setView(paneViewFor({ view: this.view, hasSession: !!cellTerminal(this) }, kind));
  }

  // updateView: the session list was just refreshed (app.js refreshSessions).
  // The pane may now be about another session; the renderer repaints itself.
  updateView() {
    if (this.view === "terminal") return;
    this._syncView();
    const term = cellTerminal(this);
    if (this._viewHandle && typeof this._viewHandle.update === "function" && term) this._viewHandle.update(term.id);
    this._viewBackOn();
  }

  // _syncView makes the host match this.view: absent on Terminal; otherwise in
  // the body, filled by the kind's renderer for the pane's agent, refilled only
  // when the kind or the session changes (a renderer's half-typed field must
  // survive every other repaint).
  _syncView() {
    const term = cellTerminal(this);
    const mobile = typeof mobileActive === "function" && mobileActive(window.innerWidth);
    if (this.view !== "terminal" && (!term || mobile)) this.view = "terminal";
    this.body.classList.toggle("has-view", this.view !== "terminal"); // hides the tab under it (desktop.css)
    if (typeof paintSteerToggle === "function") paintSteerToggle(); // ◧ follows the focused pane's Access
    if (this.view === "terminal") { this._dropView(); return; }
    // The view is the agent's half: out of the document with it while the shell fills the pane, and kept for its return.
    if (halfOf(this) === "shell") { this.body.classList.remove("has-view"); return; }
    if (!this._viewHost) {
      const h = document.createElement("div");
      h.className = "pane-view";
      h.tabIndex = -1;
      h.setAttribute("role", "region");
      h.addEventListener("scroll", () => this._viewScrolled(), { passive: true });
      for (const ev of ["wheel", "touchmove", "pointerdown", "keydown"]) h.addEventListener(ev, () => this._viewMoved(), { passive: true });
      this._viewHost = h;
    }
    const host = this._viewHost;
    const key = this.view + "\n" + term.id;
    if (host.parentElement !== this.body) {
      this.body.appendChild(host);
      if (key === this._viewKey) this._viewTo(this._viewBack === null ? this._viewTop : this._viewBack); // out of the document it lost its scroll
    }
    if (key === this._viewKey) return;
    this._disposeView();
    host.replaceChildren();
    host.dataset.view = this.view;
    host.setAttribute("aria-label", this.view === "access" ? "Access" : "Activity");
    this._viewKey = key;
    const render = paneViewRenderers[this.view];
    let h = null;
    try {
      h = typeof render === "function" ? render(host, term.id) : paintPaneViewPlaceholder(host, this.view, term);
    } catch (err) {
      // A broken renderer must not take the pane (or the poll) down with it.
      console.error("pane view " + this.view + ":", err);
      host.replaceChildren();
      paintPaneViewPlaceholder(host, this.view, term);
    }
    this._viewHandle = typeof h === "function" ? { dispose: h } : h || null;
    this._viewTo(term._viewTop || 0); // where its session left it (viewPark)
    term._viewTop = 0;
    // What it shows may still be on its way: each time it grows, on to the place.
    if (this._viewRo) this._viewRo.disconnect();
    const inner = host.firstElementChild;
    this._viewRo = inner && typeof ResizeObserver === "function" ? new ResizeObserver(() => this._viewBackOn()) : null;
    if (this._viewRo) this._viewRo.observe(inner);
  }

  // _viewTo: the view is to be read `top` px down, as soon as it is that tall, unless the user moves in it first.
  _viewTo(top) {
    this._viewTop = top;
    this._viewBack = top;
    this._viewBackOn();
  }

  _viewBackOn() {
    if (this._viewBack === null || !this._viewHost) return;
    this._viewHost.scrollTop = this._viewBack;
    if (this._viewHost.scrollTop >= this._viewBack - 1) this._viewBack = null; // there: from here on the browser keeps what is read in place
  }

  _viewMoved() { this._viewBack = null; }

  _viewScrolled() {
    if (this._viewBack === null && this._viewHost && this._viewHost.isConnected) this._viewTop = this._viewHost.scrollTop;
  }

  _disposeView() {
    const h = this._viewHandle;
    this._viewHandle = null;
    this._viewKey = "";
    if (h && typeof h.dispose === "function") {
      try { h.dispose(); } catch (err) { console.error("pane view dispose:", err); }
    }
  }

  _dropView() {
    this._disposeView();
    if (this._viewRo) { this._viewRo.disconnect(); this._viewRo = null; }
    if (this._viewHost) { this._viewHost.remove(); this._viewHost = null; }
  }

  // --- companion-shell dock ------------------------------------------------
  // The public dock API: dockShell, activateShell, undockShell, detachShell,
  // removeShell, showShells, setDockPlacement, setDockRatio, hideDock, dockTabFor,
  // focusedShell and dockLinkedShells. Every one keeps the rule that a shell id
  // is attached in exactly one TerminalTab on the page.
  //
  // A dock belongs to its PARENT SESSION (#431). Its side, size, active shell,
  // Hide and shell list are that session's state (shellDocks, page-wide), and a
  // pane draws the state of the session in its front tab. The shells of a parent
  // behind another tab stay attached here, as that parent's own tab does, and are
  // simply not drawn. Each docked tab carries its parent's id (_dockOf).

  // dock → what this pane draws: {placement, ratio, hidden, ids, active} of the
  // session in the front tab, `ids` being its shells attached here in tab order.
  // null when the front tab is not a terminal, or has no shell docked here.
  get dock() {
    const t = this.activeTab;
    return t && t.kind === "terminal" ? this._dockOfParent(t.id) : null;
  }

  _dockOfParent(pid) {
    const st = shellDockOf(pid);
    if (!st) return null;
    const ids = st.ids.filter((id) => { const t = this.dockTabs.get(id); return !!t && t._dockOf === pid; });
    if (!ids.length) return null;
    return { placement: st.placement, ratio: st.ratio, hidden: st.hidden, ids, active: ids.includes(st.active) ? st.active : ids[0] };
  }

  // _parentTab(pid) → this pane's terminal tab for that session, or null.
  _parentTab(pid) {
    return (pid && this.tabs.find((t) => t.kind === "terminal" && t.id === pid)) || null;
  }

  // _dockShell → the shell of the dock that goes with the front tab, or null (no dock, or hidden): the pane's other half,
  // on screen or behind its strip (halfOf).
  _dockShell() {
    const d = this.dock;
    if (!d || d.hidden) return null;
    return this.dockTabs.get(d.active) || null;
  }

  // _shownShell → the docked TerminalTab on screen, or null (none, or the agent's half is maximized).
  _shownShell() {
    return halfOf(this) === "agent" ? null : this._dockShell();
  }

  // dockTabFor(id) → the TerminalTab docked here for that session, or null.
  dockTabFor(id) { return this.dockTabs.get(id) || null; }

  // focusedShell → the docked shell the operator last pressed into, while it is
  // on screen; null otherwise, and always on mobile, where the dock is not drawn.
  // focusedTerminal() asks this first, so insert path, paste and the per-session
  // commands reach the shell. The pane's focus ring stays on the cell.
  focusedShell() {
    if (halfOf(this) === "shell") return this._dockShell(); // the agent is hidden: no press gives it the keys
    if (!this._dockFocus) return null;
    if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return null;
    return this._shownShell();
  }

  _noteDockFocus(target) {
    // The splitter is the dock's edge, not the shell: a drag leaves focus alone.
    if (this._dockSplit && this._dockSplit.contains(target)) return;
    if (halfOf(this)) return; // one half on screen: it has the keys, wherever the press lands
    const inDock = !!(this._dockEl && this._shownShell() && this._dockEl.contains(target));
    if (inDock === this._dockFocus) return;
    this._dockFocus = inDock;
    if (this === focusedCell) this._dockFocusMoved();
  }

  // _dockFocusMoved: focusedTerminal() changed without the focused cell
  // changing, so the selected row that follows it is repainted. Not the rail:
  // it stays on the pane's agent (focusedPaneTerminal). Never a header
  // rebuild: this runs from a mousedown (see setFocusedCell).
  _dockFocusMoved() {
    if (typeof syncSelectedRow === "function") syncSelectedRow();
  }

  // _adoptShell files a live tab in the dock of parent `pid`, without rendering
  // and without touching the session's state: the caller says what it means.
  _adoptShell(tab, pid) {
    tab.onUpdate = () => this.syncDockBar();
    tab._dockOf = pid;
    this.dockTabs.set(tab.id, tab);
  }

  // dockShell(id, name, pid) docks shell `id` under its parent `pid` (a tab of
  // this pane; looked up in the session list when not given), shows it with the
  // keyboard (activateShell) and returns its TerminalTab. The single way a shell
  // enters a dock by hand: it never builds a second TerminalTab for a session
  // already open. One docked here is only activated; one open in another pane
  // (its tab or its dock) is MOVED, socket intact; one that is a tab of this very
  // pane stays that tab and is activated. The caller decides where (placeShell).
  dockShell(id, name, pid) {
    if (this.dockTabs.has(id)) { this.activateShell(id); return this.dockTabs.get(id); }
    const own = this.tabs.find((t) => t.kind === "terminal" && t.id === id);
    if (own) { this.activate(own); return own; }
    // A shell with no parent known has no dock to belong to: nothing is attached
    // where it would never be drawn (the callers always name the parent).
    const parent = pid || shellParentId(id);
    if (!parent || !this._parentTab(parent)) return null;
    const tab = takeTerminalTab(id) || new TerminalTab(id, name);
    this._adoptShell(tab, parent);
    shellDockPut(parent, keptJoin(shellDockOf(parent), id));
    if (halfOf(this)) maxEnd(); // a new shell shows both halves
    // Shown, focused and saved exactly as a click on its strip tab would.
    this.activateShell(id);
    if (typeof syncSelectedRow === "function") syncSelectedRow();
    return tab;
  }

  // activateShell(id) shows that docked shell (un-hiding its dock) and gives it
  // the keyboard and focusedTerminal(). A dock is drawn only under its parent, so
  // the parent's tab comes to the front first. false when it is not docked here.
  activateShell(id) {
    const tab = this.dockTabs.get(id);
    if (!tab) return false;
    const pid = tab._dockOf;
    const parent = this._parentTab(pid);
    if (!parent) return false; // never the keyboard for a shell that cannot be drawn here
    if (this.activeTab !== parent) this.activate(parent);
    if (halfOf(this) === "agent") maxEnd(); // the hidden half was asked for
    shellDockPut(pid, Object.assign(keptJoin(shellDockOf(pid), id), { hidden: false }));
    this._dockFocus = true;
    this.renderBody();
    tab.onShow?.(); // fit + keyboard
    this._fitDock();
    filesOff(this, pid);
    if (this === focusedCell) this._dockFocusMoved();
    return true;
  }

  // detachShell(id) takes a shell out of this pane's dock WITHOUT ending its view:
  // the tab comes back with its socket open, for a caller that re-homes it (own
  // pane, undock, another pane). null when it is not docked here. The session's
  // dock state is not touched: each caller says what the move means.
  detachShell(id) {
    const tab = this.dockTabs.get(id);
    if (!tab) return null;
    this.dockTabs.delete(id);
    tab.onUpdate = null;
    delete tab._dockOf;
    const wasFocus = this._dockFocus;
    if (!this._shownShell()) this._dockFocus = false;
    this.renderBody();
    this._fitDock();
    if (wasFocus && this === focusedCell) this._dockFocusMoved();
    return tab;
  }

  // removeShell(id, closed) closes a docked shell's view (its socket closes; the
  // session keeps running, like closing a tab) and takes it out of its session's
  // dock. `closed`: the user closed it from the dock, so the parent's next opening
  // does not dock it again (an ended or killed shell is simply gone).
  removeShell(id, closed) {
    const t = this.dockTabs.get(id);
    const pid = t && t._dockOf;
    const tab = this.detachShell(id);
    if (!tab) return;
    tab.dispose?.();
    shellDockPut(pid, keptLeave(shellDockOf(pid), id, !!closed));
  }

  // showShells(ids) shows these running shells of the pane's session beside it, at the side and size its dock had (#482): the
  // header's Shells button and its menu. One closed from the dock is docked again, one open as a tab of its own is moved in
  // with its socket (dockLinkedShells); none is attached a second time. The shell that was active is in front again, or the
  // first of these when that one was on screen all along.
  showShells(ids) {
    const term = cellTerminal(this);
    if (!term || !ids.length) return;
    const st = shellDockOf(term.id) || newKept();
    shellDockPut(term.id, Object.assign({}, st, { ids: st.ids.concat(ids.filter((id) => !st.ids.includes(id))), closed: st.closed.filter((id) => !ids.includes(id)) }));
    this.dockLinkedShells(term.id);
    revealShell(ids.includes(st.active) ? st.active : ids[0]);
  }

  // undockShell(id) turns a docked shell into an ordinary tab of this pane, the
  // active one: the phone, which draws no dock, opens it this way. The same tab
  // object, so nothing re-attaches. Its session still keeps it in the dock, so a
  // desktop width docks it again (dockLinkedShells). Returns it, or null.
  undockShell(id) {
    const tab = this.detachShell(id);
    if (tab) this.addTab(tab);
    return tab;
  }

  // _frontState(patch): changes the state of the session whose dock is drawn.
  _frontState(patch) {
    const pid = this.activeTab.id;
    shellDockPut(pid, Object.assign({}, shellDockOf(pid), patch));
  }

  // setDockPlacement("below" | "right"): anything else is "below" (shelldock.js).
  setDockPlacement(p) {
    if (!this.dock) return;
    if (halfOf(this)) maxEnd(); // a side is a place beside the other half: both are shown
    this._frontState({ placement: dockPlacementOf(p), hidden: false });
    this.renderBody();
    this._fitDock();
  }

  // setDockRatio(r): the dock's share of the pane, clamped to what the splitter
  // can draw. The splitter calls it once, when the drag ends.
  setDockRatio(r) {
    if (!this.dock) return;
    this._frontState({ ratio: clampDockRatio(r) });
    this.body.style.setProperty("--dock-ratio", String(this.dock.ratio));
    this._fitDock();
  }

  // hideDock takes the dock out of view. The shells keep running AND keep
  // their tabs and sockets here, so the sidebar row (openTerminal) brings the
  // dock back without a second attach. Kept with the session's state.
  hideDock() {
    if (!this.dock) return;
    this._frontState({ hidden: true });
    const wasFocus = this._dockFocus;
    this._dockFocus = false;
    this.renderBody();
    this._fitDock();
    if (wasFocus && this === focusedCell) this._dockFocusMoved();
    if (typeof syncSelectedRow === "function") syncSelectedRow();
  }

  // dockLinkedShells(pid) docks the shells of parent `pid`, a tab of this pane
  // that has just come in (opened, restored, or the window widened past the
  // phone's breakpoint): keptMembers, its kept shells then its other running
  // linked ones, minus those closed from the dock. A shell open elsewhere as a tab
  // of its own (own pane) stays there; a kept one the phone showed as a tab is
  // taken back, socket intact. Desktop only: the phone draws no dock and attaches
  // none. The session keeps its side, size, Hide and active shell.
  dockLinkedShells(pid, sessions) {
    if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
    if (!this._parentTab(pid)) return;
    const list = sessions || lastSessions || [];
    const st = shellDockOf(pid);
    const kept = st ? st.ids : [];
    const members = keptMembers(st, pid, list);
    let added = false;
    for (const id of members) {
      if (this.dockTabs.has(id)) continue;
      let tab = null;
      if (terminalTabFor(id)) {
        if (!kept.includes(id) || dockHolding(id)) continue; // open as a tab of its own: it stays where it is
        tab = takeTerminalTab(id);
      } else {
        const s = list.find((x) => x && x.id === id);
        tab = new TerminalTab(id, (s && s.name) || id);
      }
      if (!tab) continue;
      this._adoptShell(tab, pid);
      added = true;
    }
    const here = (id) => { const t = this.dockTabs.get(id); return !!t && t._dockOf === pid; };
    const ids = kept.concat(members.filter((id) => !kept.includes(id))).filter(here);
    if (!ids.length && !st) return;
    const base = st || newKept();
    shellDockPut(pid, Object.assign({}, base, { ids, active: ids.includes(base.active) ? base.active : ids[0] || null }));
    if (added && this.activeTab && this.activeTab.id === pid) { this.renderBody(); this._fitDock(); }
  }

  // _moveShellsTo(other, pid) hands the docked shells of parent `pid` (of every
  // parent, for null) to another pane: applyCap folding a pane, a parent moved to
  // a pane of its own. Tabs are carried, never disposed; the state is the
  // session's and goes nowhere.
  _moveShellsTo(other, pid) {
    for (const [id, t] of [...this.dockTabs]) {
      if (pid != null && t._dockOf !== pid) continue;
      this.dockTabs.delete(id);
      other._adoptShell(t, t._dockOf);
    }
    if (!this._shownShell()) this._dockFocus = false;
  }

  // _dropOrphanShells closes the views of docked shells whose parent is no longer
  // a tab here (sockets close, sessions keep running, the state stays).
  _dropOrphanShells() {
    for (const [id, t] of [...this.dockTabs]) {
      if (this._parentTab(t._dockOf)) continue;
      this.dockTabs.delete(id);
      t.dispose?.();
    }
    if (!this._shownShell()) this._dockFocus = false;
  }

  // _dropDock closes every docked view (sockets close, sessions keep running).
  _dropDock() {
    for (const t of this.dockTabs.values()) t.dispose?.();
    this.dockTabs = new Map();
    this._dockFocus = false;
  }

  // _fitDock refits both halves through the terminals' own fit path, once
  // layout has settled. (Each terminal's ResizeObserver also catches it; this
  // covers a change that leaves the element's box where it was.)
  _fitDock() {
    requestAnimationFrame(() => {
      if (halfOf(this) !== "shell") this.activeTab?.fit?.();
      this._shownShell()?.fit();
    });
  }

  // syncDockBar repaints the shell bar when what it shows moved (labels come
  // from the session list, so a poll can renumber them). Keyed, never per
  // poll: a bar rebuilt between mousedown and click would eat the click.
  syncDockBar() {
    const shell = this._shownShell();
    if (shell && this._dockEl) this._renderDockBar(shell);
    this.syncHalf(); // or its strip, while the agent's half is maximized
  }

  // _renderDock builds the dock node once and refreshes its bar and body.
  _renderDock(shell) {
    if (!this._dockEl) this._buildDock();
    this._renderDockBar(shell);
    if (this._dockBody.firstChild !== shell.el) this._dockBody.replaceChildren(shell.el);
    const right = (this.dock || {}).placement === "right";
    this._dockSplit.setAttribute("aria-orientation", right ? "vertical" : "horizontal");
  }

  _buildDock() {
    const dock = document.createElement("div");
    dock.className = "dock";
    const split = document.createElement("div");
    split.className = "dock-split";
    split.setAttribute("role", "separator");
    split.title = "Drag to resize the shell, double-click to reset";
    const bar = document.createElement("div");
    bar.className = "dock-bar";
    const body = document.createElement("div");
    body.className = "dock-body";
    dock.append(split, bar, body);
    this._dockEl = dock;
    this._dockSplit = split;
    this._dockBar = bar;
    this._dockBody = body;
    // The drag writes one CSS variable per move and nothing else: the ratio is
    // committed (saved, terminals refit) once, on release. The body's box is
    // measured once per drag, at the press.
    split.addEventListener("pointerdown", (e) => {
      if (!this.dock || e.button !== 0) return;
      e.preventDefault();
      split.setPointerCapture(e.pointerId);
      split.classList.add("dragging");
      const rect = this.body.getBoundingClientRect();
      const placement = this.dock.placement;
      let r = null;
      const move = (ev) => {
        r = dockRatioFromPointer(placement, rect, ev.clientX, ev.clientY);
        this.body.style.setProperty("--dock-ratio", String(r));
      };
      const up = (ev) => {
        try { split.releasePointerCapture(ev.pointerId); } catch (_) {}
        split.classList.remove("dragging");
        split.removeEventListener("pointermove", move);
        split.removeEventListener("pointerup", up);
        split.removeEventListener("pointercancel", up);
        if (r !== null) this.setDockRatio(r);
      };
      split.addEventListener("pointermove", move);
      split.addEventListener("pointerup", up);
      split.addEventListener("pointercancel", up);
    });
    split.addEventListener("dblclick", () => this.setDockRatio(newDock().ratio));
  }

  // _dockBarModel: what the shell bar shows, as plain data (also its repaint key).
  _dockBarModel(shell) {
    const list = lastSessions || [];
    const find = (id) => list.find((x) => x.id === id) || null;
    const d = this.dock;
    const tabs = d.ids.map((id) => {
      const s = find(id);
      const t = this.dockTabs.get(id);
      const st = t && t.status() !== "connected" ? t.status() : "";
      return { id, label: s ? shellLabel(s, list) : (t && t.name) || "shell", on: id === d.active, st };
    });
    const s = find(shell.id);
    const chip = s && typeof deskContainmentChip === "function"
      ? deskContainmentChip(s, typeof boxRuntime === "string" ? boxRuntime : "") : null;
    const cwd = (s && s.cwd) || shell.cwd || "";
    return { tabs, chip, cwd, placement: d.placement, canAdd: !!window.shellProfile, full: halfOf(this) === "shell" };
  }

  // _renderDockBar paints the shell bar (spec 5.5; sl-1.png, v5-3.png): the
  // strip `shell 1 · shell 2 · +`, the containment chip, the cwd, then Below,
  // Right, Own pane, Maximize (this half) and Hide. Every label goes in through textContent.
  _renderDockBar(shell) {
    const m = this._dockBarModel(shell);
    const key = JSON.stringify(m);
    if (key === this._dockBarKey && this._dockBar.firstChild) return;
    this._dockBarKey = key;
    const el = (tag, text) => {
      const n = document.createElement(tag);
      if (text != null) n.textContent = text;
      if (tag === "button") n.type = "button";
      return n;
    };
    const strip = el("div");
    strip.className = "dock-tabs";
    strip.setAttribute("role", "tablist");
    strip.setAttribute("aria-label", "Shells");
    m.tabs.forEach((t, i) => {
      if (i) { const dot = el("span", "·"); dot.className = "dock-dot"; dot.setAttribute("aria-hidden", "true"); strip.append(dot); }
      const b = el("button", t.label);
      b.className = "dock-tab" + (t.on ? " on" : "");
      b.setAttribute("role", "tab");
      b.setAttribute("aria-selected", t.on ? "true" : "false");
      b.title = t.st ? t.label + " · " + t.st : t.label;
      b.onclick = (e) => { e.stopPropagation(); this.activateShell(t.id); };
      strip.append(b);
      if (t.st) { const st = el("span", t.st); st.className = "dock-st"; strip.append(st); }
    });
    if (m.canAdd) {
      const dot = el("span", "·"); dot.className = "dock-dot"; dot.setAttribute("aria-hidden", "true");
      const add = el("button", "+");
      add.className = "dock-add";
      add.title = "+ Shell for the same session, docked here";
      add.setAttribute("aria-label", add.title);
      add.onclick = (e) => {
        e.stopPropagation();
        spawnShellIn(this, "dock", add, "…"); // the session's side: "+" never moves its dock
      };
      strip.append(dot, add);
    }
    const kids = [strip];
    if (m.chip) {
      const chip = el("span", m.chip.text);
      chip.className = "ph-chip " + m.chip.tone;
      if (m.chip.title) chip.title = m.chip.title;
      kids.push(chip);
    }
    const cwd = el("span", typeof shortPath === "function" ? shortPath(m.cwd) : m.cwd);
    cwd.className = "dock-cwd mono";
    cwd.title = m.cwd;
    kids.push(cwd);
    const ics = el("span");
    ics.className = "dock-ics";
    const ic = (glyph, label, on, run, name) => {
      const b = el("button");
      b.className = "dock-ic" + (on ? " on" : "");
      b.title = label;
      b.setAttribute("aria-label", name || label);
      if (on !== null) b.setAttribute("aria-pressed", on ? "true" : "false");
      b.append(glyph);
      b.onclick = (e) => { e.stopPropagation(); run(); };
      return b;
    };
    ics.append(
      ic(dockIcon("below"), "Below", m.placement === "below", () => this.setDockPlacement("below")),
      ic(dockIcon("right"), "Right", m.placement === "right", () => this.setDockPlacement("right")),
      ic(dockIcon("own"), "Own pane", null, () => { const t = this._shownShell(); if (t) moveToOwnPane(this, t); }),
      ic(uiIcon(m.full ? ICON_PANE_CTL.restore : ICON_PANE_CTL.maximize, { size: 14 }), (m.full ? "Restore" : "Maximize") + maxKeyHint(), null,
        () => toggleHalf(this, "shell"), m.full ? "Show both halves" : "Maximize the shell"),
      ic(dockIcon("hide"), "Hide (the shells keep running)", null, () => this.hideDock()),
    );
    kids.push(ics);
    this._dockBar.replaceChildren(...kids);
  }

  renderBar() {
    // Desktop: the one-line pane header. Mobile hides .cell-bar altogether and
    // keeps the tab strip below exactly as it was.
    if (typeof mobileActive === "function" && !mobileActive(window.innerWidth)) {
      this.renderHeader();
      this.bar.hidden = this.tabs.length === 0;
      this.el.classList.toggle("focus", this === focusedCell);
      this.syncNeeds();
      return;
    }
    const tabs = this.tabs.map((t) => {
      const b = document.createElement("div");
      b.className = "tab" + (t === this.activeTab ? " act" : "");
      // Activity dot leads a terminal tab (viewer tabs have no activity). Re-
      // emitted here every rebuild, so it survives renderBar wiping the strip.
      if (t.kind === "terminal" && typeof t.activity === "function") {
        const a = activityClass(t.activity(), typeof t.needWhy === "function" ? t.needWhy() : "");
        const dot = document.createElement("span");
        dot.className = a.cls;
        if (a.title) { dot.title = a.title; dot.setAttribute("role", "img"); dot.setAttribute("aria-label", a.title); }
        b.append(dot);
      }
      const label = document.createElement("span");
      label.className = "tab-label";
      label.textContent = t.title();
      label.title = t.title();
      b.onclick = () => this.pick(t);
      const st = document.createElement("span");
      st.className = "tab-st";
      // The healthy steady state ("connected") is the common case and carries no
      // information beyond "this tab works" — the mockup (D1) shows just the name
      // + context%, so suppress that one word. Every other status ("connecting…",
      // "reconnecting…", "error", "taken over", "ended", …) is a real signal and
      // still renders.
      st.textContent = t.status() === "connected" ? "" : t.status();
      const x = document.createElement("button");
      x.className = "tab-x"; x.textContent = "×"; x.title = "Close tab";
      x.onclick = (e) => { e.stopPropagation(); this.closeTab(t); };
      b.append(label, st);
      // The session's agent account, when it is not the default: a tab is
      // where you type into it, so the account must be visible right there.
      if (t.kind === "terminal") {
        const ts = (lastSessions || []).find((x) => x.id === t.id);
        const ab = acctBadgeEl(ts);
        if (ab) b.append(ab);
        const awsb = awsBadgeEl(ts);
        if (awsb) b.append(awsb);
      }
      // Per-window context readout (claude only; usageTab is "" otherwise). Re-
      // emitted every rebuild from the tab's stored usage, like the dot above.
      if (t.kind === "terminal" && typeof t.usage === "function") {
        const ustr = usageTab(t.usage());
        if (ustr) {
          const us = document.createElement("button");
          us.type = "button";
          us.className = "tab-usage";
          us.textContent = ustr;
          const title = usageTitle(t.usage());
          us.title = (title ? title + " — " : "") + "click for context by tool";
          us.onclick = (e) => { e.stopPropagation(); openSteerFor(t.id); };
          b.append(us);
        }
      }
      // Kill lives on the TAB, not the cell: a cell can hold several session tabs
      // and killing is per-session. ⏻ ends the session, × only closes the view.
      if (t.kind === "terminal") {
        const kill = document.createElement("button");
        kill.className = "tab-kill"; kill.textContent = "⏻";
        kill.title = "End session (ends the agent)";
        kill.onclick = (e) => { e.stopPropagation(); confirmKill(t.id, t.title()); };
        b.append(kill);
      }
      b.append(x);
      return b;
    });
    const spacer = document.createElement("span");
    spacer.className = "cell-sp";
    const sh = document.createElement("button");
    sh.className = "cell-sh"; sh.textContent = "+sh";
    sh.title = "New shell beside this session, same directory and tier (" + shortcutHint("shell.below", IS_MAC) + ")";
    sh.setAttribute("aria-label", "New shell beside this session");
    // No detected shell → no quick shell; an Open session from an app run has none either (the server refuses it).
    const shTerm = cellTerminal(this);
    const shSession = shTerm ? (lastSessions || []).find((x) => x.id === shTerm.id) : null;
    sh.hidden = !window.shellProfile || !!(shSession && shSession.app_open === true);
    // spawnShellIn disables the button while in flight (and shows a bare "…" if
    // it is slow, to keep the chip its size), so the ignored second click is
    // visible, not silent.
    sh.onclick = (e) => {
      e.stopPropagation();
      spawnShellIn(this, undefined, sh, "…");
    };
    const max = document.createElement("button");
    max.className = "cell-max"; max.textContent = maximized === this ? "❐" : "⛶";
    max.title = "Maximize / restore";
    max.onclick = (e) => { e.stopPropagation(); toggleMax(this); };
    const del = document.createElement("button");
    del.className = "cell-del"; del.textContent = "×"; del.title = "Remove pane";
    del.onclick = (e) => { e.stopPropagation(); removeCell(this); };
    // Controls live in one sticky cluster so they stay reachable when the tab
    // strip overflows (a capped cell stacks many tabs: see openTerminal).
    const ctl = document.createElement("span");
    ctl.className = "cell-ctl";
    ctl.append(sh, max, del);
    this.bar.replaceChildren(...tabs, spacer, ctl);
    // An empty cell used to wear the full +sh / ⛶ / × strip over a black
    // rectangle, which reads as a broken terminal rather than an empty pane.
    // Quick-shell stays reachable from the palette ("+ Shell below") and
    // Ctrl+Shift+`. NOTE: .cell-bar carries an author `display: flex`, so the
    // hidden attribute alone does nothing: see .cell-bar[hidden] in the stylesheet.
    this.bar.hidden = this.tabs.length === 0;
    this.el.classList.toggle("focus", this === focusedCell);
    this.syncNeeds();
  }

  // _shells: the running shells of the pane's session and which of them are not on screen (headerShells).
  _shells() {
    const term = cellTerminal(this);
    return headerShells(term ? term.id : null, lastSessions || [], shellPlace);
  }

  // syncShells redraws the header when its shell button must change: + Shell to Shells N or back, or another N. Keyed like
  // syncHeaderName, so a poll that moves nothing never rebuilds a header under a press.
  syncShells() {
    if (!this.tabs.length || (typeof mobileActive === "function" && mobileActive(window.innerWidth))) return;
    if (shellsKey(this._shells()) !== this._shKey) this.renderBar();
  }

  // _shellsCtl(m): the header's Shells button and the arrow beside it, for shells that run but are not on screen (#482).
  // The words show them again; the arrow's menu (shellRows) shows one, or all, or starts a new one. The two buttons are made
  // once and repainted, so a header rebuilt under an open menu still has the arrow the menu gives the keyboard back to.
  // A narrow header has no arrow: its rows are in the ⋯ menu, with Maximize and Close pane.
  _shellsCtl(m) {
    if (!this._shEls) {
      const words = document.createElement("button");
      words.type = "button";
      words.className = "btn btn-ghost btn-sm ph-shell ph-shells";
      const count = document.createElement("span");
      count.className = "ph-shn";
      words.append(uiIcon(ICON_LOCKED.shell, { size: 14, cls: "ph-sh-i" }), "Shells", count);
      words.onclick = (e) => { e.stopPropagation(); closeSessionMenu(false); this.showShells(this._shells().off); };
      const arrow = document.createElement("button");
      arrow.type = "button";
      arrow.className = "btn btn-ghost btn-icon btn-sm ph-sh-more";
      arrow.append(uiIcon(ICON_LOCKED.collapse, { size: 14 }));
      arrow.title = "Pick a shell, or start a new one";
      arrow.setAttribute("aria-label", "Shell menu");
      arrow.setAttribute("aria-haspopup", "menu");
      arrow.menuOpen = (on) => arrow.setAttribute("aria-expanded", on ? "true" : "false"); // placeSessionMenu, closeSessionMenu
      arrow.menuOpen(false);
      arrow.onclick = (e) => { e.stopPropagation(); toggleSessionMenuAt(arrow, null, shellRows(this)); };
      this._shEls = { words, count, arrow };
    }
    const { words, count, arrow } = this._shEls;
    const n = m.shells.length;
    count.textContent = String(n);
    words.title = n === 1 ? "Show this session's shell again (it is still running)" : "Show this session's shells again (they are still running)";
    words.setAttribute("aria-label", "Shells " + n + ", show " + (n === 1 ? "it" : "them") + " again");
    return this._narrow ? [words] : [words, arrow];
  }

  // renderHeader builds the desktop pane header (spec 5.3): one line, fixed
  // slot order, empty slots collapse. Left: dot, name (a switcher when the pane
  // holds several tabs), chips, the meta `model · ctx N% · $cost`. Right: Terminal ·
  // Activity · Access, the Files toggle, + Shell (Shells N while some are not on screen), then ⋯ ⛶ × on hover. paneHeaderModel (deskshell.js) owns
  // what shows; this only paints it. Rebuilt on every renderBar like the strip
  // it replaces, so no listener outlives its node.
  renderHeader() {
    if (this.tabs.length === 0) { this.bar.replaceChildren(); return; }
    const t = this.activeTab;
    const term = cellTerminal(this);
    const sid = term ? term.id : null;
    if (!term) this.view = "terminal"; // a view needs the agent it describes (_syncView drops the host)
    const s = sid ? (lastSessions || []).find((x) => x.id === sid) || null : null;
    const nowMs = Date.now();
    const m = paneHeaderModel({
      tab: t, session: t && t.kind === "terminal" ? s : null, nowMs,
      boxRuntime: typeof boxRuntime === "string" ? boxRuntime : "", narrow: this._narrow,
    });
    this._hdrKey = headerSyncKey(m.name, s, nowMs, t && t.kind === "terminal" && typeof t.usage === "function" ? t.usage() : null); // see syncHeaderName
    // Classes are assigned as literals at each call site (not passed in), so
    // classnames.test.js can see every one of them.
    const el = (tag, text) => {
      const n = document.createElement(tag);
      if (text != null) n.textContent = text;
      if (tag === "button") n.type = "button";
      return n;
    };

    const main = el("div");
    main.className = "ph-main";
    // The session record's dot (deskDot) when the pane has one; the terminal's own
    // pushed activity only without a record; a viewer has none (headerDot).
    const a = headerDot(m, t);
    if (a) {
      const dot = el("span");
      // An open write window rings it in red, as the sidebar row's dot (the kit's .dot.is-elevated, M6.4).
      dot.className = a.cls + " ph-dot" + (m.elevated ? " is-elevated" : "");
      // Narrow: the connection state (see .ph-st below) joins the title.
      const st = this._narrow && t && t.kind === "terminal" && typeof t.status === "function" && t.status() !== "connected" ? t.status() : "";
      const title = [a.title, st].filter(Boolean).join(" \u00B7 ");
      if (title) { dot.title = title; dot.setAttribute("role", "img"); dot.setAttribute("aria-label", title); }
      main.append(dot);
    }
    // Several tabs in one pane: the name is a switcher, `name ▾ · N` (spec 7).
    let name;
    if (this.tabs.length > 1) {
      name = el("button");
      name.className = "ph-name ph-switch";
      const nm = el("span", m.name);
      nm.className = "ph-nm";
      const cnt = el("span");
      cnt.className = "ph-cnt";
      cnt.append(uiIcon(ICON_LOCKED.collapse, { size: 12 }), " \u00B7 " + this.tabs.length);
      name.append(nm, cnt);
      name.title = paneTitle(m.name, t, s, this.tabs.length);
      name.setAttribute("aria-haspopup", "menu");
      name.onclick = (e) => { e.stopPropagation(); openTabSwitcher(name, this); };
    } else {
      name = el("span", m.name);
      name.className = "ph-name";
      // The focused session's cwd: the one status-bar fact with no other home.
      name.title = paneTitle(m.name, t, s, 1);
    }
    main.append(name);
    // A connection state other than the healthy one is a real signal (the old
    // strip showed it too): connecting…, reconnecting…, ended, taken over. A
    // narrow header is dot + name + ONE chip (D9), so there it rides in the
    // dot's title instead.
    const stText = t && t.kind === "terminal" && typeof t.status === "function" && t.status() !== "connected" ? t.status() : "";
    if (stText && !this._narrow) {
      const st = el("span", stText);
      st.className = "ph-st";
      main.append(st);
    }
    for (const c of m.chips) {
      // A tier chip declares its glyph (c.icon, deskContainmentChip): drawn before the word. The write and cloud chips have none.
      const chip = el("span");
      if (c.icon) chip.append(uiIcon(ICON_LOCKED["tier-" + c.icon], { size: 11 }), c.text);
      else chip.textContent = c.text;
      chip.className = "ph-chip " + c.tone + (c.icon ? " has-tier" : "");
      if (c.title) chip.title = c.title;
      main.append(chip);
    }
    // The agent account, when it is not the default: where you type into a
    // session, the account must be visible (it was on the old tab).
    if (!this._narrow && t && t.kind === "terminal") {
      const ab = acctBadgeEl(s);
      if (ab) main.append(ab);
    }
    // The meta, `opus-5.5 · effort high · ~/w448 · ctx 34% · $1.20` (F13): one kit .ph-meta line of up to
    // five items, the model (raw id in its title), the effort, the working folder (full path in its title),
    // the ctx button and the cost. The wrap places
    // units in this order and drops the LAST first, so the order IS the priority: the cost
    // gives way first, then ctx, the folder, the effort, then the model (F14: the model label is the point). Each
    // unit after the first LEADS with its " · " (decoration, aria-hidden), so whatever is
    // left never ends on a lone separator: see .ph-meta in desktop.css.
    const units = [];
    if (m.model) {
      const mo = el("span", m.model);
      mo.className = "ph-model";
      if (m.modelTitle) mo.title = m.modelTitle;
      units.push(["mi-model", mo]);
    }
    if (m.effort) {
      const ef = el("span", m.effort);
      ef.className = "ph-effort";
      ef.title = m.effort; // the full text, as the folder's title is its full path (the unit is capped)
      units.push(["mi-effort", ef]);
    }
    if (m.folder) {
      const fo = el("span", m.folder);
      fo.className = "ph-folder";
      if (m.folderTitle) fo.title = m.folderTitle;
      units.push(["mi-folder", fo]);
    }
    if (m.ctx && sid) {
      // R2: the same action as the old tab's usage chip, Context by tool.
      const ctx = el("button", m.ctx);
      ctx.className = "ph-ctx";
      const u = t.usage();
      const ut = typeof usageTitle === "function" ? usageTitle(u) : "";
      ctx.title = "Context used " + u.pct + "%" + (ut ? " \u00B7 " + ut : "") + " \u2014 click for context by tool";
      ctx.onclick = (e) => { e.stopPropagation(); openPaneView(sid, "activity"); };
      units.push(["mi-ctx", ctx]);
    }
    if (m.cost) {
      const cost = el("span", m.cost);
      cost.className = "ph-cost";
      cost.title = "Session cost (all conversations since start, as Analytics counts it)";
      units.push(["mi-cost", cost]);
    }
    if (units.length) {
      const meta = el("span");
      meta.className = "ph-meta";
      units.forEach(([kind, node], i) => {
        const unit = el("span");
        unit.className = "ph-mi " + kind;
        if (i > 0) {
          const sp = el("span", " \u00B7 ");
          sp.className = "ph-msep";
          sp.setAttribute("aria-hidden", "true");
          unit.append(sp);
        }
        unit.append(node);
        meta.append(unit);
      });
      main.append(meta);
    }

    const side = el("div");
    side.className = "ph-side";
    const tabs = el("div");
    const defs = paneTabs(!!term);
    tabs.className = paneTabsClass(defs);
    tabs.setAttribute("role", "group");
    tabs.setAttribute("aria-label", "Pane views");
    // Terminal, Activity and Access are the pane's views (.on, one of the three).
    // Files is not a view: it is the drawer's toggle, a button after the tabs
    // (below), pressed while the drawer is open (paintDrawerTabs), so exactly one
    // tab looks selected (G6). A pane of files has no views: Files is its one tab.
    // Each tab is ONE button holding its icon and its label: a narrow pane shows
    // the icon (CSS, desktop.css), so the tab keeps its name either way (#13).
    const withIcon = (b, def) => {
      const ico = el("span");
      ico.className = "ph-ico";
      ico.append(tabIcon(def.icon));
      const lbl = el("span", def.label);
      lbl.className = "ph-lbl";
      b.append(ico, lbl);
      return b;
    };
    const tabButton = (def) => {
      const b = el("button");
      b.title = def.label;
      b.setAttribute("aria-label", def.label);
      return withIcon(b, def);
    };
    const filesPress = (b) => {
      b.dataset.k = "files";
      b.onclick = (e) => { e.stopPropagation(); headerDrawerPress(this, "files", sid, e); };
    };
    for (const def of defs) {
      const b = tabButton(def);
      if (def.id === "terminal") {
        b.className = "ph-tab" + (t === term && this.view === "terminal" ? " on" : "");
        b.onclick = (e) => {
          e.stopPropagation();
          // Terminal means "show me the agent": its tab, and no drawer or view over it.
          if (typeof closeDrawerFor === "function") closeDrawerFor(sid);
          if (this.activeTab !== term) this.activate(term, { agent: true });
          else this.setView("terminal");
        };
      } else if (def.id === "files") {
        b.className = "ph-tab";
        filesPress(b);
      } else {
        b.className = "ph-tab" + (this.view === def.id ? " on" : "");
        b.dataset.v = def.id;
        b.setAttribute("aria-pressed", this.view === def.id ? "true" : "false");
        b.onclick = (e) => {
          e.stopPropagation();
          // A keyboard press on an unfocused pane focuses it first (a mouse press
          // already has), so the view and the keyboard land on the same pane.
          if (focusedCell !== this) setFocusedCell(this);
          this.toggleView(def.id);
        };
      }
      tabs.append(b);
    }
    const sep = el("span");
    sep.className = "ph-sep";
    side.append(tabs, sep);
    if (term) {
      // A ghost button, not a tab: its pressed look is the kit's raise + 1px ring.
      const fdef = paneFilesToggle();
      const files = el("button");
      files.className = "btn btn-ghost btn-sm ph-files";
      files.title = "Files dock (" + shortcutHint("files.toggle", IS_MAC) + ")";
      files.setAttribute("aria-label", fdef.label);
      files.setAttribute("aria-pressed", "false");
      withIcon(files, fdef);
      filesPress(files);
      side.append(files);
    }
    // The words and the plus glyph both stay: wide shows "+ Shell", the compact rule (desktop.css) hides the words and
    // shows the glyph, so the button keeps its name (aria-label) either way.
    const sh = el("button");
    sh.append(uiIcon(ICON_ACTION.add, { size: 14, cls: "ph-sh-i" }), "+ Shell");
    sh.setAttribute("aria-label", "Shell");
    sh.className = "btn btn-ghost btn-sm ph-shell";
    sh.title = "New shell for this session, same directory and tier, docked below by default (" + shortcutHint("shell.below", IS_MAC) + ")";
    sh.hidden = !window.shellProfile || !m.canShell; // no detected shell → no quick shell; an Open session has none either
    sh.onclick = (e) => {
      e.stopPropagation();
      // Docks at the session's kept side ("below" only for its first dock): the
      // button never flips Right to Below.
      spawnShellIn(this, "dock", sh);
    };
    // Shells that run and are not on screen come first: the button then says how many there are and brings them back, and a new
    // one is in its menu. With every shell on screen it stays + Shell: the dock's own strip names them.
    const shells = this._shells();
    this._shKey = shellsKey(shells);
    const back = shells.off.length > 0;
    side.append(...(back ? this._shellsCtl(shells) : [sh]));
    // A narrow header keeps ONE control, ⋯, always in the flow: Maximize and
    // Close pane move into its menu, because a hover overlay would sit on top of
    // the Access tab and + Shell. ⛶ stays in the flow only while pinned, so the
    // way back from a maximized pane is never hidden.
    const narrow = this._narrow;
    const pane = maximized === this;
    // One ⛶, for one thing: beside a visible dock it is the agent's half (the shell's is in the dock's bar), without one the
    // whole pane. A pane maximized before it had a dock keeps its own way back in ⋯, which then stays drawn.
    const dock = !!this._dockShell();
    this._hdrDock = dock;
    const pinned = dock ? halfOf(this) === "agent" : pane;
    const paneBack = pane && dock && !halfOf(this);
    const maxPress = () => (dock ? toggleHalf(this, "agent") : toggleMax(this));
    let more = null;
    if (s || narrow || paneBack) {
      // The same menu as the sidebar row's ⋯, End session included (spec 7).
      more = el("button");
      more.append(uiIcon(ICON_ACTION.more, { size: 14 }));
      more.className = "ph-ic ph-more" + (paneBack ? " stay" : "");
      more.title = narrow ? "Pane and session actions" : "Session actions";
      more.setAttribute("aria-label", more.title);
      more.setAttribute("aria-haspopup", "menu");
      const restore = { label: "Restore pane", run: () => toggleMax(this) };
      const paneItems = narrow ? [
        dock ? { label: pinned ? "Show both halves" : "Maximize the agent", run: maxPress } : pane ? restore : { label: "Maximize pane", run: maxPress },
        ...(paneBack ? [restore] : []),
        { label: "Close pane (the session keeps running)", run: () => removeCell(this) },
      ] : paneBack ? [restore] : null;
      // The arrow's rows and Saved, read at the press: where each shell is, and what the session takes, may have changed since the
      // header was drawn.
      more.onclick = (e) => {
        e.stopPropagation();
        const rows = narrow && back ? [...paneItems, { sep: true }, ...shellRows(this)] : paneItems;
        const saved = s && svMenuRow(this, s.id);
        toggleSessionMenuAt(more, s, saved ? [...(rows ? [...rows, { sep: true }] : []), saved] : rows);
      };
    }
    // ⛶ stays visible while maximized: a stored maximized pane must always have
    // its way back (spec 7, localStorage hazards).
    const max = el("button");
    max.append(uiIcon(pinned ? ICON_PANE_CTL.restore : ICON_PANE_CTL.maximize, { size: 14 }));
    max.className = "ph-ic ph-max" + (pinned ? " pin" : dock ? " stay" : "");
    max.title = (pinned ? "Restore" : "Maximize") + maxKeyHint();
    max.setAttribute("aria-label", !dock ? (pinned ? "Restore" : "Maximize") : pinned ? "Show both halves" : "Maximize the agent");
    max.onclick = (e) => { e.stopPropagation(); maxPress(); };
    const del = el("button");
    del.append(uiIcon(ICON_ACTION.close, { size: 14 }));
    del.className = "ph-ic ph-del";
    del.title = "Close pane (the session keeps running)";
    del.setAttribute("aria-label", "Close pane");
    del.onclick = (e) => { e.stopPropagation(); removeCell(this); };
    // One wrapper for the icons: a wide header lays them out in the flow
    // (display: contents), hover-revealed; a narrow one shows ⋯ alone (D9).
    const ics = el("span");
    ics.className = "ph-ics" + (narrow ? " nar" : "");
    ics.append(...(narrow ? (pinned ? [more, max] : [more]) : more ? [more, max, del] : [max, del]));
    side.append(ics);

    const had = this._shEls && [this._shEls.words, this._shEls.arrow].find((b) => b === document.activeElement);
    this.bar.replaceChildren(main, side);
    if (had && side.contains(had)) had.focus({ preventScroll: true }); // the same button, back in the page
    // The meta is new: observe it instead of the one just replaced, then fit it now (the bar is
    // laid out; a pane with no layout gets nothing hidden, and the observer fires when it has).
    const metaEl = this.bar.querySelector(".ph-meta");
    if (this._metaRo) {
      this._metaRo.disconnect();
      if (metaEl) this._metaRo.observe(metaEl);
    }
    if (metaEl) fitPaneMeta(metaEl);
    paintDrawerTabs(this);
  }

  // syncNeeds paints the pane's "this agent needs you" state: an amber frame and
  // the ask strip, so the question can be answered without leaving the wall.
  // Driven by the same activity push that moves the tab's dot. On a phone the
  // strip is the same one, mounted under the header in #term-ask instead of in
  // the pane (syncStrip, mountNeedStrip).
  //
  // The strip is rebuilt only when the state or the session changes, never on
  // every render: it holds a text field, and rebuilding it under a typing
  // operator drops the caret.
  syncNeeds() {
    this.syncElev(); // the write banner: made on desktop, and the one thing a crossing to a phone removes
    this.syncStrip();
    this.syncHalf(); // after the strip, which it hides while the agent is
  }

  // syncElev: the write-access banner for the pane's SESSION (its terminal tab,
  // even while a viewer tab is active, so it stays over Files and a docked Shell).
  // paneElevSync (elevbanner.js) creates, updates or removes it, and removes it on
  // a phone.
  syncElev() {
    if (typeof paneElevSync !== "function") return;
    const term = cellTerminal(this);
    const s = term ? (lastSessions || []).find((x) => x.id === term.id) || null : null;
    paneElevSync(this, s);
  }

  // syncStrip paints the ask strip: `div.needstrip` directly under
  // .cell-bar (on a phone: in #term-ask under the header, for the focused cell
  // only), for the pane's SESSION (its terminal tab, even while a viewer tab
  // is active, so the strip stays when Files is open). It is rebuilt only when
  // its key moves, never per poll or per tab switch: an expanded strip, a
  // half-typed reply (the desktop composer's; the phone strip has no reply
  // field, design §5b) and an SSO form all live in it.
  syncStrip() {
    // A phone has one answer area, the strip under the header: a cell that is not the focused one has none.
    const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
    if (phone && focusedCell !== this) {
      this.dropStrip();
      this._needsKey = undefined;
      this._holdSig = undefined;
      return;
    }
    const term = cellTerminal(this);
    const s = term ? (lastSessions || []).find((x) => x.id === term.id) || null : null;
    const need = s ? needStripModel(s) : null;
    // The sign-in line this tab's finished sign-in keeps (F63): under a need's
    // strip, or alone as a neutral one when nothing needs you. It frames nothing
    // (`needs` below is the need's amber frame only).
    const done = !!s && ssoDoneShown(s);
    this.el.classList.toggle("needs", !!need);
    // A phone draws no strip for a turn it would give nothing to press (screen-budget design §2 A2, phoneStripWanted): the
    // header logo's ring, the Sessions pip and the agent's own prompt still show it waits. The pane's `needs` above stays.
    // The page the agent ended its turn with (openpage.js): asked for once, and the strip is painted again when it is there.
    let page = need && typeof openPageNow === "function" ? openPageNow(s, () => this.syncStrip()) : null;
    // On a phone the page takes the terminal's place, and a row that offers what is on the screen only costs it room.
    if (phone && page && page.candidates.length === 1 && this.activeTab && this.activeTab.path === page.candidates[0].path) page = null;
    const model = phone && need && !phoneStripWanted(s, need, globalThis.repliesEnabled, done, page) ? null : need;
    // The page-local inputs the body reads beyond the session record (the same
    // list rowLocal feeds rowSig), so a flow moving on or the full text
    // arriving repaints it. The active tab kind is deliberately absent. The
    // replies switch is here as three states: stripKey reads it as on/not-on, but
    // "not heard yet" (undefined) and "answered off" (false) draw differently (the
    // replies-off line, F50), so a strip built before /api/meta answers must be
    // drawn again when it says off.
    const local = model || done ? [cardExpanded.has(s.id), cardPeekCache.has(s.id), pendingAnswers.has(s.id),
      pendingSends.has(s.id), ssoLocalSig(s.id), done, globalThis.repliesEnabled === false, page ? page.base + "/" + page.token : ""].join("|") : "";
    // The phone's strip is another build (no composer, a turn is one row): "p" keeps a strip built before a crossing
    // from being taken for the new layout's.
    const lay = phone ? "p" : "d";
    const key = model ? lay + ":" + stripKey(s, this.activeTab && this.activeTab.kind, globalThis.repliesEnabled === true) + "|" + local
      : done ? lay + "n:" + s.id + "|" + local : "";
    if (key === this._needsKey) return;
    // A half-typed reply outranks a repaint: while the reply FIELD has focus (the
    // desktop composer; on a phone only the store-unlock passphrase is a field), a
    // poll that moved only something incidental (summary, AWS connections, SSO
    // state) leaves the strip alone, as the old card's holdList did. Focus on any
    // other control (the expand text, Enable replies) holds nothing: those clicks
    // change what the strip must show. The key is NOT stored, so the repaint lands
    // on the first sync after focus leaves. A new need or ask, or a change to the
    // reply gate (stripHoldKey), still replaces it at once.
    const repOn = globalThis.repliesEnabled === true;
    // The layout is part of the hold: a crossing of the phone edge rebuilds at once, in the new layout's flavour, even with
    // the reply field focused (the held strip would be the other layout's build).
    const holdSig = model ? lay + stripHoldKey(s, repOn) : "";
    const ae = document.activeElement;
    if (this._strip && model && holdSig === this._holdSig && ae && ae.matches && ae.matches(".fld") && this._strip.contains(ae)) return;
    // A send in flight keeps its strip too (F65): the Send button is saying
    // "Sending…" and the line under the field waits for the outcome, and a
    // rebuild mid-request would leave both on a node that is gone. The key is not
    // stored, so the first sync after the send settles repaints if anything moved.
    if (this._strip && model && holdSig === this._holdSig && pendingSends.has(s.id)) return;
    this._needsKey = key;
    this._holdSig = holdSig;
    this.dropStrip();
    if (model || done) {
      const how = Object.assign({}, phone ? { phone: true } : null, page ? { page } : null);
      this._strip = Object.keys(how).length ? buildNeedStrip(s, model, () => positionDrawer(), how)
        : buildNeedStrip(s, model, () => positionDrawer());
      mountNeedStrip(this, this._strip);
    }
    // The drawer hangs below the strip too (positionDrawer), so it moves with it.
    if (typeof positionDrawer === "function") positionDrawer();
  }

  // dropStrip removes the pane's strip. A focused reply field removed from the
  // page may or may not fire its blur, and replyFocused (app.js) holds the
  // session list's rebuild, so it is cleared here rather than left to the event.
  dropStrip() {
    if (!this._strip) return;
    if (this._strip.contains(document.activeElement) && typeof replyFocused !== "undefined") replyFocused = false;
    this._strip._dispose?.();
    this._strip.remove();
    this._strip = null;
  }

  // repaintReply brings the answer strip up to date with the poll (syncStrip
  // rebuilds it when its key moved). Driven once
  // per poll from refreshSessions (app.js), because syncNeeds only rebuilds
  // on an activity transition (setActivity is a no-op when the value is
  // unchanged), so a session whose replyable flag is revoked, or that enters
  // a tool call, while its activity stays "waiting" would otherwise never
  // repaint until activity next moves — the strip would keep looking
  // answerable after the real gate had already closed.
  //
  // Never rebuilds the strip unless its key moved (syncStrip), so a caret
  // mid-reply is untouched.
  repaintReply() {
    // The poll may have changed what the strip shows (the ask, the need, replies
    // on/off); syncStrip rebuilds only when its key moved.
    if (typeof mobileActive === "function" && !mobileActive(window.innerWidth)) { this.syncHeaderName(); this.syncElev(); this.syncStrip(); this.syncDockBar(); if (!shellStarting(this)) this.syncShells(); return; } // syncDockBar ends in syncHalf
    // A phone's strip has no reply row to paint in place since screen-budget design §5b: `Reply…` opens the sheet.
    this.syncStrip();
  }

  // syncHeaderName: the desktop header paints the session's name and cost from
  // the polled list (and the effort and working folder from the tab's usage), so a rename (this tab's PATCH resolves before the next
  // poll) or a cost change must repaint it. Rebuilds only when headerSyncKey
  // moved: a header rebuilt on every poll would eat the press that lands during
  // it (see setFocusedCell).
  syncHeaderName() {
    const t = this.activeTab;
    if (!t || t.kind !== "terminal") return;
    const s = (lastSessions || []).find((x) => x.id === t.id) || null;
    const name = (s && (s.name || s.id)) || t.name || "";
    if (headerSyncKey(name, s, Date.now(), typeof t.usage === "function" ? t.usage() : null) !== this._hdrKey) this.renderBar();
  }

  dispose() {
    if (this._ro) { this._ro.disconnect(); this._ro = null; }
    if (this._metaRo) { this._metaRo.disconnect(); this._metaRo = null; }
    this.dropStrip();
    this._dropView();
    this.tabs.forEach((t) => t.dispose?.());
    this._dropDock(); // the docked views go with the pane; the shells keep running
  }
}

// dockIcon: the shell bar's placement glyphs (ICON_DOCK_PLACE, iconmap.js): Below and Right draw the pane with
// the dock's half filled, Own pane two overlapping windows, Hide a cross. Any other kind draws the cross.
function dockIcon(kind) {
  return uiIcon(iconOf(ICON_DOCK_PLACE, kind, "x"), { size: 14 });
}

// fitPaneMeta: mark the units of a pane header's meta that the wrap pushed off its line
// (.mi-off, visibility: hidden: not focusable, not announced) and clear the mark on those
// that fit again. The rule itself is deskshell.js's metaUnitsOff.
function fitPaneMeta(meta) {
  const units = Array.from(meta.children);
  const off = metaUnitsOff(units.map((u) => u.getBoundingClientRect().top), meta.getBoundingClientRect());
  units.forEach((u, i) => u.classList.toggle("mi-off", off[i]));
}

// tabIcon: the pane header's tab glyphs (ICON_PANE_TAB, iconmap.js), for a pane too narrow for the tab's word
// (#13). The tab's title and aria-label carry the meaning; the glyph is decoration.
function tabIcon(kind) {
  return uiIcon(iconOf(ICON_PANE_TAB, kind), { size: 14 });
}

// takeTerminalTab(id) takes an open session's TerminalTab out of wherever it
// is (a pane's tabs or a dock) WITHOUT disposing it, for a caller that re-homes
// it: a session admits one socket, so moving is the only safe way to show it
// somewhere else. null when it is not open on this page.
function takeTerminalTab(id) {
  for (const c of cells) {
    if (c.dockTabs.has(id)) return c.detachShell(id);
    const t = c.tabs.find((x) => x.kind === "terminal" && x.id === id);
    if (t) { c.detachTab(t); return t; }
  }
  return null;
}

// dockHolding(id) → the cell whose dock holds that session, or null.
function dockHolding(id) {
  return cells.find((c) => c.dockTabs.has(id)) || null;
}

// shellPlace(id) → where that shell is on the page now, in the words its menu and palette rows show: "on screen" (its dock is
// drawn, whichever of its shells is in front), "own pane" (the front tab of a pane that is drawn), or "hidden" (its dock is
// hidden, behind another tab or behind the maximized agent; closed from the dock; in a pane that is not drawn).
function shellPlace(id) {
  const max = currentMaximized();
  for (const c of max ? [max] : cells) {
    if (c._shownShell() && c.dock.ids.includes(id)) return "on screen";
    if (c.activeTab && c.activeTab.kind === "terminal" && c.activeTab.id === id) return "own pane";
  }
  return "hidden";
}

// shellsKey: what the header's shell button is drawn from: "" for + Shell, else the count.
function shellsKey(m) {
  return m.off.length ? String(m.shells.length) : "";
}

// shellStarting: a new shell is being started from this pane (spawnShellIn, app.js). A poll may list it before it is docked;
// the header waits, or it would say "Shells 1" for a moment. Docking it draws the header anyway.
function shellStarting(cell) {
  return typeof shellSpawning !== "undefined" && shellSpawning.has(cell);
}

// shellRows(cell): the rows of the header's shells menu ({label, note, icon, run}, kitMenuNodes): each running shell, shown
// where it is (its dock, or its own pane) as its sidebar row does; then all of them beside the agent, and a new one.
function shellRows(cell) {
  const { shells } = cell._shells();
  const term = cellTerminal(cell);
  const st = term && shellDockOf(term.id);
  const rows = shells.map((x) => ({ label: x.label, note: x.place, run: () => revealShell(x.id) }));
  rows.push({ sep: true });
  if (shells.length > 1) {
    rows.push({
      label: shells.length === 2 ? "Show both beside the agent" : "Show all " + shells.length + " beside the agent",
      icon: st && st.placement === "right" ? "dock-right" : "dock-below", run: () => cell.showShells(shells.map((x) => x.id)),
    });
  }
  if (window.shellProfile) rows.push({ label: "New shell", note: shortcutHint("shell.below", IS_MAC), run: () => spawnShellIn(cell, "dock") });
  return rows;
}

// shellParentId(id) → the session a shell is a companion of (the server's
// parent_id), or null.
function shellParentId(id) {
  const s = (lastSessions || []).find((x) => x && x.id === id);
  return (s && s.parent_id) || null;
}

// paneShellModel: the grid as shelldock.js's placeShell / revealPlan read it.
// `dock.ids` is every shell docked in the pane, under any of its parents: a
// shell attached there is open there, drawn or not.
function paneShellModel() {
  return { cells: cells.map((c) => ({ tabs: c.tabs, dock: { ids: [...c.dockTabs.keys()] }, active: c.activeTab })) };
}

// dockAllLinkedShells docks the shells of every session open in a pane
// (Cell.dockLinkedShells): after a restore, and when the window widens past the
// phone's breakpoint (app.js), where a kept shell the phone opened as a tab goes
// back into its dock. A no-op on the phone.
function dockAllLinkedShells(sessions) {
  for (const c of cells.slice()) {
    for (const t of c.tabs.slice()) {
      if (t.kind === "terminal" && cells.includes(c) && c.tabs.includes(t)) c.dockLinkedShells(t.id, sessions);
    }
  }
}

// buildSSODoneLine: the line a pane keeps after this tab finished an AWS sign-in
// (F63): the toast's own words, which are the part to act on (tell the agent to
// retry), and the kit's ghost close (the x glyph). role="status" so it is read once as it appears,
// as the toast was: only on the line's first appearance for this sign-in
// (ssoDoneFirstShow, app.js). The strip is rebuilt whenever something else on it
// moves, and a rebuilt live region would read the same sentence out again.
function buildSSODoneLine(s) {
  const row = document.createElement("div");
  row.className = "ssodone";
  if (ssoDoneFirstShow(s.id)) row.setAttribute("role", "status");
  const txt = document.createElement("span");
  txt.className = "ssodone-txt";
  txt.textContent = SSO_DONE_TOAST;
  const x = document.createElement("button");
  x.type = "button";
  x.className = "btn btn-ghost btn-icon btn-sm";
  x.setAttribute("aria-label", "Dismiss");
  x.title = "Dismiss";
  x.append(uiIcon(ICON_ACTION.close, { size: 14 }));
  x.onclick = (e) => { e.stopPropagation(); dismissSSODone(s.id); };
  // Only where the session already takes replies: one press sends the fixed retry text through the reply path.
  if (ssoRetryOffer(s)) {
    const retry = document.createElement("button");
    retry.type = "button";
    retry.className = "btn btn-sm";
    retry.textContent = "Tell it to retry";
    retry.onclick = (e) => { e.stopPropagation(); ssoRetry(s.id); };
    row.append(txt, retry, x);
  } else {
    row.append(txt, x);
  }
  return row;
}

// buildNeedStrip: the desktop ask strip (spec 5.3). The amber label (muted, on
// the panel, for a finished turn: .is-done), then
// renderNeedsBody's blocks (app.js): the one-line mono text (click expands it to
// the full message), Yes/No and the composer ONLY when replies are on and the
// session is replyable, and Open terminal. D24: with replies off that is the
// whole strip. Every string in it is agent-controlled and goes in through
// textContent (renderNeedsBody and the label here); nothing is parsed as HTML.
// An SSO or store-locked session shows its own sign-in / unlock body instead of
// the ask text (cardContent decides) and gets the .rich layout.
// With `model` null the strip is only the sign-in line this tab's finished
// sign-in keeps (ssoDoneShown): neutral, as a finished turn is. Otherwise the line,
// when kept, is the strip's last row.
// onSize runs when the strip's height changes, so the drawer under it follows.
// opts = { phone: true } builds the phone's strip (#term-ask): renderNeedsBody's phone body, then the kept
// sign-in line. No inline reply row (screen-budget design §5b): `Reply…` opens the reply sheet, which holds the
// last message, the 1/2/3 quick replies, the text field and Send. A turn (not an ask, not a sign-in or unlock
// form) is `.is-turn`: one row, the label and `Reply…` (design §2 A3, phone.css).
function buildNeedStrip(s, model, onSize, opts) {
  const phone = !!(opts && opts.phone);
  const strip = document.createElement("div");
  strip.className = "needstrip";
  strip.dataset.sid = s.id;
  let rich = false;
  if (model) {
    const c = cardContent(s);
    rich = !!(c.sso || c.unlock || c.login);
    if (rich) strip.classList.add("rich");
    if (cardExpanded.has(s.id)) strip.classList.add("open");
    // A finished turn is neutral (F21-B), with or without a background task
    // (#104); only an agent blocked on you is amber.
    if (model.tone === "done" || model.tone === "background") strip.classList.add("is-done");
    const label = document.createElement("span");
    label.className = "ns-label";
    label.textContent = stripLabel(model.label);
    strip.append(label, renderNeedsBody(s, Object.assign({ strip: true }, phone ? { phone: true } : null, opts && opts.page ? { page: opts.page } : null)));
    if (phone && !rich && !c.ask) strip.classList.add("is-turn");
  } else {
    strip.classList.add("is-done");
  }
  // Not in a sign-in or unlock form, which lays itself out as a row (.rich).
  if (!rich && ssoDoneShown(s)) strip.append(buildSSODoneLine(s));
  let ro = null;
  if (typeof ResizeObserver === "function" && typeof onSize === "function") {
    ro = new ResizeObserver(() => onSize());
    ro.observe(strip);
  }
  strip._dispose = () => { if (ro) { ro.disconnect(); ro = null; } };
  return strip;
}

// phoneStripWanted: whether the phone keeps a strip for session `s` whose need model is `model` (screen-budget design §2
// A2, §5b). False exactly for a turn (not an ask) whose strip would carry nothing to press: not a sign-in, login or unlock form
// (.rich), no kept sign-in line (`ssoDone`, ssoDoneShown), and no `Reply…` (replies on, `repliesOn === true`, and a
// claude session; replies not heard yet count as off), and no page to open (`page`, openPageNow). Pure: no DOM. A null model is not a turn: true.
function phoneStripWanted(s, model, repliesOn, ssoDone, page) {
  if (!model || !s || ssoDone || page) return true;
  const c = cardContent(s);
  if (c.ask || c.sso || c.unlock || c.login) return true;
  return repliesOn === true && !!s.claude;
}

// mountNeedStrip puts a built strip where this layout shows it: a pane's under its header (and its write
// banner, when there is one), a phone's in #term-ask under the page header, replacing whatever it held.
function mountNeedStrip(cell, strip) {
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) {
    const slot = document.getElementById("term-ask");
    if (!slot) return;
    slot.replaceChildren(strip);
    slot.hidden = false;
    return;
  }
  (cell._elev || cell.bar).after(strip);
}

// mobileAskSync keeps #term-ask in step with the focused cell on a phone: every cell syncs (only the focused
// one keeps a strip, and only when phoneStripWanted), the focused cell's kept strip is put back when something took the slot's content away
// (a crossing from the desktop layout), and the slot hides when empty. On the desktop the slot is always
// empty and hidden: the strips are in the panes. Called from renderMobileChips, which every focus change and
// every poll reaches.
function mobileAskSync() {
  const slot = document.getElementById("term-ask");
  if (!slot) return;
  if (!(typeof mobileActive === "function" && mobileActive(window.innerWidth))) {
    slot.replaceChildren();
    slot.hidden = true;
    return;
  }
  for (const c of cells) c.syncStrip();
  const mine = focusedCell && focusedCell._strip;
  if (mine && mine.parentNode !== slot) mountNeedStrip(focusedCell, mine);
  else if (!mine) slot.replaceChildren();
  slot.hidden = !slot.firstChild;
}

// `aside`: `cell` is about to fill the screen again (openTerminal): Files goes out of the way first, so it follows nowhere and asks
// nothing about its edits; drawerBackLate brings it back if the pane does not fill the screen after all.
function setFocusedCell(cell, aside) {
  if (focusedCell === cell) return;
  setFocusedCellRaw(cell);
  // Another pane than the maximized one (a session opened there, from anywhere): it could not be seen, so the maximize ends.
  // Its pane keeps what filled the screen, for openTerminal to bring back; a press in a pane that is on screen leaves it as it is seen.
  let files = null;
  if (cell && maximized && maximized !== cell) { maxPark(maximized); files = maxStep(true); }
  if (aside) drawerHold(files, cellTerminal(cell).id);
  else if (files) drawerBack(files);
  maxLeftTake(cell);
  // Only the focus ring changes, so only the ring is touched. renderBar() here
  // rebuilt every bar, including the button under the pointer, and this runs
  // from the cell's mousedown, so mouseup landed on a fresh node and the click
  // never fired: the first press of ⛶ / +sh / × on an unfocused pane was eaten.
  // renderBar keeps its own toggle, so a later rebuild still paints the ring.
  cells.forEach((c) => c.el.classList.toggle("focus", c === focusedCell));
  syncFocusedTree(); // tree follows the focused tab
  renderSteerRail(); // and so does the rail: it describes the focused session
  if (typeof paintSteerToggle === "function") paintSteerToggle(); // ◧: the new pane's Access view or not
  if (typeof syncSelectedRow === "function") syncSelectedRow();
  scheduleSaveLayout();
}

// focusedTerminal returns the terminal receiving the operator's keys: a docked
// shell they pressed into (Cell.focusedShell), else the terminal tab active in
// the focused cell, else null. Insert path, paste, zoom and the selected row
// follow it, so they reach the shell.
function focusedTerminal() {
  const sh = focusedCell ? focusedCell.focusedShell() : null;
  return sh || focusedPaneTerminal();
}
// focusedPaneTerminal: the terminal tab active in the focused cell, ignoring
// its dock: the pane's AGENT. The steer rail and the pane views describe this
// one, because the pane header (cellTerminal) names it: a grant or a reply must
// go to the session the pane is titled with, never to a shell docked beside it.
function focusedPaneTerminal() {
  const t = focusedTab();
  return t && t.kind === "terminal" ? t : null;
}
// focusedTab is the tab showing in the focused cell, of any kind. focusedTerminal
// narrows it; the file tree needs the unnarrowed one, because a viewer is also
// something to follow.
function focusedTab() {
  return (focusedCell && focusedCell.activeTab) || null;
}
// eachTerminal / eachViewer iterate live tabs across all cells: used by fontPrefs
// to apply a changed default to every open terminal / viewer. Docked shells are
// terminals too (font, activity, usage, "in a pane"): each cell's tabs, then its dock.
function eachTerminal(cb) {
  for (const c of cells) {
    for (const t of c.tabs) if (t.kind === "terminal") cb(t);
    for (const t of c.dockTabs.values()) cb(t);
  }
}
function eachViewer(cb) {
  for (const c of cells) for (const t of c.tabs) if (t.kind === "viewer") cb(t);
}
// cellCwd → the working dir a new shell for this cell should start in: the active
// terminal's cwd, else the most recent terminal tab in the cell that resolved one
// (so a cell showing a file viewer still opens the shell where its agent lives),
// else "": the server falls back to default_cwd.
function cellCwd(cell) {
  if (!cell) return "";
  const act = cell.activeTab;
  if (act && act.kind === "terminal" && act.cwd) return act.cwd;
  for (let i = cell.tabs.length - 1; i >= 0; i--) {
    const t = cell.tabs[i];
    if (t.kind === "terminal" && t.cwd) return t.cwd;
  }
  return "";
}

// cellTerminal → the terminal tab a pane is about: the active tab when it is
// one, else the terminal last shown in the cell (a file opened over an agent
// still belongs to that agent), else the newest terminal tab, else null.
function cellTerminal(cell) {
  if (!cell) return null;
  const act = cell.activeTab;
  if (act && act.kind === "terminal") return act;
  if (cell._lastTerm && cell.tabs.includes(cell._lastTerm)) return cell._lastTerm;
  for (let i = cell.tabs.length - 1; i >= 0; i--) if (cell.tabs[i].kind === "terminal") return cell.tabs[i];
  return null;
}

// openPaneView shows the Activity or Access view (`kind`) of session `sid` in
// the pane that holds it, opening its terminal first when no pane does; no
// `sid` means the focused pane's agent. A docked shell's id lands on the agent
// its dock hangs off (paneViewTarget): a view never describes a shell docked
// beside it. Opens, never toggles (the header tab toggles: Cell.toggleView).
// The palette, the header's context %, the ⋯ menu's Context by tool and the
// sidebar's "SSO expired · Sign in" use it. false on mobile, which has no views.
function openPaneView(sid, kind) {
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return false;
  // Held (the page is asking about unsaved changes): true, "handled", so a caller's own fallback (open the terminal) does
  // not also run; the view opens once the page is shut, on Discard.
  if (closePageHolds(() => openPaneView(sid, kind))) return true;
  // A docked shell's view is its parent's (#431: the dock is the parent's): the
  // parent's tab is found, and brought to the front below.
  const dh = sid != null ? dockHolding(sid) : null;
  const under = dh && dh.dockTabFor(sid)._dockOf;
  if (under) sid = under;
  const model = () => ({ cells: cells.map((c) => ({ term: (cellTerminal(c) || {}).id || null, tabs: c.tabs, dock: { ids: [...c.dockTabs.keys()] } })) });
  let at = paneViewTarget(model(), sid, cells.indexOf(focusedCell));
  if (!at && sid != null) {
    const s = (lastSessions || []).find((x) => x.id === sid);
    openTerminal(sid, (s && (s.name || s.id)) || sid);
    at = paneViewTarget(model(), sid, cells.indexOf(focusedCell));
  }
  if (!at) return false;
  filesGiveWay(at.sid);
  const cell = cells[at.cellIndex];
  const t = cell.tabs.find((x) => x.kind === "terminal" && x.id === at.sid);
  setFocusedCell(cell);
  // Another of the pane's terminals in front: bring this one up first (activate
  // returns the pane to Terminal, so the view is set after it).
  if (t && cellTerminal(cell) !== t) cell.activate(t, { agent: true });
  cell.setView(kind);
  filesOff(cell, at.sid);
  drawerBackLate();
  return true;
}

// paintPaneViewPlaceholder fills a view whose kind has no renderer yet
// (paneViewRenderers): its name and the session it describes.
function paintPaneViewPlaceholder(host, kind, term) {
  const s = (lastSessions || []).find((x) => x.id === term.id);
  const wrap = document.createElement("div");
  wrap.className = "pv-ph";
  const h = document.createElement("h2");
  h.className = "pv-ph-t";
  h.textContent = kind === "access" ? "Access" : "Activity";
  const n = document.createElement("div");
  n.className = "pv-ph-s";
  n.textContent = (s && (s.name || s.id)) || term.title();
  wrap.append(h, n);
  host.append(wrap);
  return null;
}

// tabsLearnWhere(list): the terminals that do not know their session's folder yet take it from this session list. A tab asks
// for it once, when it is made; without this a lost answer left it with none for good, and the dock then showed the
// previous session's tree under this one's name (#480). true when one learned.
function tabsLearnWhere(list) {
  let learned = false;
  for (const c of cells) {
    for (const t of [...c.tabs, ...c.dockTabs.values()]) {
      if (t.kind !== "terminal" || t.cwd || typeof t.learnWhere !== "function") continue;
      if (t.learnWhere((list || []).find((s) => s && s.id === t.id))) learned = true;
    }
  }
  return learned;
}

// syncFocusedTree re-roots the file tree to whatever the focused TAB resolves
// to — a terminal's cwd, or the directory holding the file a viewer is showing.
// treeFollowTarget owns that decision and returns null when there is nothing to
// follow, in which case the tree holds its current root. No-op while a
// terminal's cwd is unresolved; the terminal calls this again once it arrives.
//
// It reads focusedTab(), not focusedTerminal(): keying on terminals alone left
// the tree showing project Y while the focused pane displayed a file from X.
function syncFocusedTree() {
  if (typeof treeFollowTarget !== "function" || typeof syncTreeToRoot !== "function") return;
  const tab = focusedTab();
  const target = treeFollowTarget(tab);
  // The Files drawer holding a dirty buffer for another session (it asks, or
  // the user kept it) keeps the tree there too, so tree, header and viewer
  // name one session. A Discard runs this again, unheld.
  const held = typeof drawerKeepsTree === "function" && drawerKeepsTree();
  if (target && !held) {
    // On a phone the tree marks the session a terminal follows to. Under a viewer's folder the marks stay as they are: the dock keeps
    // its marks whatever the root, and the tree shows only those under the root it is at. syncTreeToRoot re-roots only when the key
    // changes, so a root picked by hand (marks off) holds until another tab is focused.
    if (typeof mobileActive === "function" && mobileActive(window.innerWidth) && typeof mobileFilesSet === "function" &&
        typeof lastSyncedKey !== "undefined" && target.key !== lastSyncedKey && tab && tab.kind === "terminal") {
      mobileFilesSet(tab.id);
    }
    syncTreeToRoot(target.root, target.key);
  }
  // The desktop drawer describes the focused pane too, so it follows the same
  // change. It only repaints classes and text: this runs from a cell's
  // mousedown, where a rebuilt header would eat the click.
  if (typeof drawerFollowFocus === "function") drawerFollowFocus();
  // And a phone's header, chips and answer strip: until they are painted another session's Yes and No stand over this one's terminal.
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth) && typeof renderMobileChips === "function") renderMobileChips();
}

function ensureFirstCell() {
  if (cells.length === 0) cells.push(new Cell());
  if (!focusedCell) setFocusedCellRaw(cells[0]);
}

function focusedCellOrCreate() {
  if (!focusedCell) ensureFirstCell();
  return focusedCell;
}

function removeCell(cell) {
  cell.dispose();
  cells = cells.filter((c) => c !== cell);
  const files = maximized === cell ? maxClear() : null;
  if (focusedCell === cell) setFocusedCellRaw(null);
  if (cells.length === 0) ensureFirstCell();
  if (!focusedCell) setFocusedCellRaw(cells[cells.length - 1]);
  renderGrid();
  maxAlone(files); // the maximize that hid Files went with its pane
  refreshSessions();
  scheduleSaveLayout();
  // Focus moved via setFocusedCellRaw, so nothing has re-rooted the tree — and
  // because the surviving cell is ALREADY focused by the time the user clicks
  // it, setFocusedCell's equality guard would eat the repair click too. This is
  // the call that makes closing a pane leave a correct tree behind.
  syncFocusedTree();
  renderSteerRail();
}

// --- maximize ----------------------------------------------------------------
// One cell fills the grid (`maximized`), as a whole or with one of its two halves
// (`maxInfo.half`): its agent, or the shell docked with it. Files goes out of the
// way meanwhile (drawerAside: hidden, not closed), and Restore brings it back.
// Per window, stored with the layout; the phone draws neither (currentMaximized).

// halfOf(cell) → the half that fills the cell now, "agent" or "shell", or null: not maximized, maximized as a whole, on a
// phone, or with no visible dock, where there are no halves. The one reader of what is drawn.
function halfOf(cell) {
  const h = maxInfo && maxInfo.half;
  return h && cell && currentMaximized() === cell && cell._dockShell() ? h : null;
}

// toggleMax: the pane as a whole.
function toggleMax(cell) {
  if (closePageHolds(() => toggleMax(cell))) return;
  if (maximized !== cell) { maxStart(cell, null); return; }
  maxEnd(true);
  cell._focusShown();
}

// toggleHalf: one half of the pane, or both again when one is maximized, whichever was asked. Nothing to do without a dock.
function toggleHalf(cell, half) {
  if (closePageHolds(() => toggleHalf(cell, half))) return;
  if (!halfOf(cell)) {
    if (cell._dockShell()) maxStart(cell, half === "shell" ? "shell" : "agent");
    return;
  }
  maxEnd();
  cell._focusShown();
}

function maxStart(cell, half) {
  if (cell.activeTab) cell.activeTab._kept = false; // made by hand: it stays, whatever its agent asks
  for (const c of cells) if (c.activeTab) c.activeTab._under = false; // and over whom
  setFocusedCell(cell); // the keys go where the eye does; it also ends another pane's maximize
  const was = maximized === cell ? { files: (maxInfo && maxInfo.files) || null } : null;
  maxInfo = { half, files: drawerAside(), pane: half ? was : null };
  maximized = cell;
  if (half) cell._dockFocus = half === "shell";
  maxPaint(cell);
  cell._focusShown();
  scheduleSaveLayout();
}

// maxEnd goes one step back: from a half to the pane when that was maximized first, else to the grid. `all`: to the grid.
// Files comes back if the step that ends had hidden it. Never takes the keyboard: its callers know what was asked for.
function maxEnd(all) {
  const files = maxStep(all);
  if (files) drawerBack(files);
}

// maxStep is that step without Files: what it had hidden is returned (or null), for a caller that brings it back when the session that
// was asked for is in front.
function maxStep(all) {
  const cell = maximized;
  if (!cell) return null;
  let files;
  if (!all && maxInfo && maxInfo.half && maxInfo.pane) {
    files = maxInfo.files;
    maxInfo = { half: null, files: maxInfo.pane.files, pane: null };
  } else files = maxClear();
  maxPaint(cell);
  scheduleSaveLayout();
  return files;
}

// maxClear forgets the maximize without drawing (its caller draws) and returns what it had hidden of Files, for drawerBack.
function maxClear() {
  const i = maxInfo;
  maximized = null;
  maxInfo = null;
  return i ? i.files || (i.pane && i.pane.files) || null : null;
}

function maxPaint(cell) {
  cell.renderBody();
  renderGrid();
  cell._fitDock();
  if (typeof syncSelectedRow === "function") syncSelectedRow(); // the row follows the terminal that has the keys
}

// viewPark: `cell` is about to show another tab: the one in front keeps the view it is on and where that was read.
function viewPark(cell) {
  const t = cell.activeTab;
  if (!t) return;
  t._view = cell.view;
  t._viewTop = cell.view === "terminal" ? 0 : cell._viewBack === null ? cell._viewTop : cell._viewBack;
}

// viewLeft: the view a tab's session was left on (viewPark). Page-local, as a view is. The terminal while its agent waits.
function viewLeft(tab) {
  const v = tab && tab._view;
  if (v) tab._view = "";
  return v && tab.kind === "terminal" && !tabWaits(tab) ? v : "terminal";
}

// tabWaits: the tab's agent is blocked on the person (attentionClass "block", whatever the need: an ask, a sign-in, a locked store).
// Nothing its session was left with may stand between them and the prompt: not a view, not its shell's half, not Files in Full mode.
function tabWaits(tab) {
  const s = tab && tab.kind === "terminal" ? (lastSessions || []).find((x) => x && x.id === tab.id) : null;
  return !!s && typeof attentionClass === "function" && attentionClass(s) === "block";
}

// tabStopped: the tab's session is stopped: a restart of the machine or of CuliBox ended it, and it can be opened again.
function tabStopped(tab) {
  const s = tab && tab.kind === "terminal" ? (lastSessions || []).find((x) => x && x.id === tab.id) : null;
  return !!s && s.stopped === true;
}

// tabIsShell: the tab is a shell: what is typed there runs.
function tabIsShell(tab) {
  const s = tab && tab.kind === "terminal" ? (lastSessions || []).find((x) => x && x.id === tab.id) : null;
  return !!s && (!!s.parent_id || s.shell_prompt === true);
}

// hidesPrompt: filling the screen with `cell` would take a session that waits for an answer, in another pane, off it. Only a maximize
// made by hand does that, never one that comes back.
function hidesPrompt(cell) {
  return !currentMaximized() && cells.some((c) => c !== cell && tabWaits(cellTerminal(c)));
}

// filesHasKeys: the keyboard is in the Files dock.
function filesHasKeys() {
  const dr = document.getElementById("drawer");
  return !!dr && !dr.hidden && dr.contains(document.activeElement);
}

// filesGiveWay: `sid` is about to be opened by name or to answer it: a forced Full steps aside before the focus moves (app.js dockGiveWay).
function filesGiveWay(sid) {
  if (typeof dockGiveWay === "function") dockGiveWay(sid);
}

// filesOff: something in `cell` was asked for by name, or waits for an answer: Files in Full mode does not stay over it. True when it did.
function filesOff(cell, sid) {
  return cell === focusedCell && typeof dockUncover === "function" && dockUncover(sid);
}

// halfPark: `cell` is about to show another tab. If one half of the pane fills it, its session keeps which one (keptHalf) for its return,
// and the pane goes back to what it was before that half was maximized. Returns what that half had hidden of Files (maxStep).
function halfPark(cell) {
  if (halfKeep(cell)) return maxStep();
  if (cell.activeTab && cell === focusedCell && !(typeof mobileActive === "function" && mobileActive(window.innerWidth))) halfForget(cell.activeTab); // left whole, by the user
  return null;
}

function halfKeep(cell) {
  const half = halfOf(cell);
  if (!half) return false;
  const sid = cell.activeTab.id;
  shellDockPut(sid, keptHalf(shellDockOf(sid), half, typeof drawerState !== "undefined" && !!drawerState.open));
  return true;
}

// halfBack: the session now in front of `cell` fills the pane with the half it was left with. True when it does: the caller draws
// (maxPaint) and gives the keyboard. What was kept is used once, also when it no longer fits: its shell ended meanwhile, or `agent` is
// asked for, or waits for an answer, and the shell would hide it, or another pane's prompt would go (hidesPrompt). The phone draws no
// halves and leaves it for the desktop; so does a pane that is not focused. `beside`: Files stays, beside the half.
function halfBack(cell, agent, beside) {
  const t = cell.activeTab;
  const sid = t && t.kind === "terminal" ? t.id : null;
  const st = shellDockOf(sid);
  if (!st || !st.half || cell !== focusedCell || (typeof mobileActive === "function" && mobileActive(window.innerWidth))) return false;
  shellDockPut(sid, keptHalf(st, null));
  if (!cell._dockShell() || ((agent || tabWaits(t)) && st.half === "shell") || hidesPrompt(cell)) return false;
  const pane = maximized === cell ? { files: (maxInfo && maxInfo.files) || null } : null;
  maxInfo = { half: st.half, files: st.halfFiles || beside ? null : drawerAside(sid), pane };
  maximized = cell;
  cell._dockFocus = st.half === "shell";
  scheduleSaveLayout();
  return true;
}

// maxPark: `cell` fills the screen, as a whole or with a half, and a session in another pane was opened. Page-local.
function maxPark(cell) {
  if (currentMaximized() !== cell) return; // a phone draws no maximize
  const i = maxInfo || {};
  cell._maxLeft = { tab: cell.activeTab, half: halfOf(cell), pane: !!i.pane, beside: typeof drawerState !== "undefined" && !!drawerState.open };
}

// maxLeftTake: what maxPark kept for `cell`, or null. Used once: a Restore after that stands.
function maxLeftTake(cell) {
  const left = (cell && cell._maxLeft) || null;
  if (left) cell._maxLeft = null;
  return left;
}

// maxLeftKeep: the half in `left` waits for its session (halfBack), when that one is still a tab of `cell`.
function maxLeftKeep(cell, left) {
  if (!left || !left.half || !cell.tabs.includes(left.tab)) return;
  shellDockPut(left.tab.id, keptHalf(shellDockOf(left.tab.id), left.half, left.beside));
}

// maxAlone: a pane went away, and with it perhaps the focus, to a pane whose half filled the screen before that one was opened. The only
// pane left shows that half again; beside others it stays as it is seen now. `files`: what a maximize that went with the pane had
// hidden: it comes back, unless that half hides it again. No one asked for this session now, so it takes no keyboard, and a file that is
// being typed in stays beside it.
function maxAlone(files) {
  const left = maxLeftTake(focusedCell);
  if (left && filesHasKeys()) left.beside = true;
  const back = !!left && !!left.half && cells.length === 1;
  if (files && back && !left.beside) drawerHold(files);
  else if (files) drawerBack(files);
  if (!back) return;
  maxReturn(focusedCell, left);
  drawerBackLate();
}

// maxReturn: the session that filled the screen when another pane's was opened is opened again: it fills it again, unless that would hide
// a prompt. `agent`: halfBack's. True when it does: the caller gives the keyboard, if it is its to give.
function maxReturn(cell, left, agent) {
  if (left.tab !== cell.activeTab) maxLeftKeep(cell, left); // another tab of its pane was opened
  if (left.tab !== cell.activeTab || currentMaximized() === cell || (typeof mobileActive === "function" && mobileActive(window.innerWidth))) return false;
  if (left.half && (!cell._dockShell() || ((agent || tabWaits(left.tab)) && left.half === "shell"))) return false;
  if (hidesPrompt(cell)) return false;
  const files = left.beside ? null : drawerAside(left.tab.id);
  maxInfo = left.half ? { half: left.half, files: left.pane ? null : files, pane: left.pane ? { files } : null } : { half: null, files, pane: null };
  maximized = cell;
  if (left.half) cell._dockFocus = left.half === "shell";
  maxPaint(cell);
  scheduleSaveLayout();
  return true;
}

// halfForget: a tab closed, or on its way to another pane, comes back whole.
function halfForget(tab) {
  const st = tab.kind === "terminal" ? shellDockOf(tab.id) : null;
  if (st && st.half) shellDockPut(tab.id, keptHalf(st, null));
}

// maxRestore: a reload brings the maximize back (applyPlan). `info` is null for a snapshot that holds only the pane. Not over a session
// that waits for an answer (#489): the shell's half gives way to its own agent, and all of it to another pane's; Files, which it had
// hidden, then comes back.
function maxRestore(cell, info) {
  let i = info || null, whole = true;
  if (!(typeof mobileActive === "function" && mobileActive(window.innerWidth))) { // a phone draws none of it: kept for the desktop width
    const files = i && (i.files || (i.pane && i.pane.files)) || null;
    if (i && i.half === "shell" && tabWaits(cell.activeTab)) {
      whole = !!i.pane;
      i = { half: null, files, pane: null };
    }
    if (!whole || hidesPrompt(cell)) {
      if (files && typeof dockKeepOpen === "function") dockKeepOpen();
      return;
    }
  }
  maximized = cell;
  maxInfo = i;
  if (currentMaximized() !== cell) { renderGrid(); return; }
  if (cell.activeTab) cell.activeTab._kept = true;
  for (const c of cells) if (c !== cell && c.activeTab) c.activeTab._under = tabStopped(c.activeTab); // whether it waits cannot be told yet (keptAsk)
  setFocusedCell(cell);
  if (maxInfo && maxInfo.half) cell._dockFocus = maxInfo.half === "shell";
  maxPaint(cell);
  cell._focusShown();
}

// maxFilesTaken: Files was opened while something is maximized (app.js applyDrawer). It stands beside the maximized half, and it
// is the user's again: Restore brings nothing back, so a Files closed by hand stays closed.
function maxFilesTaken() {
  if (!maxInfo) return;
  maxInfo = Object.assign({}, maxInfo, { files: null, pane: maxInfo.pane ? { files: null } : null });
  scheduleSaveLayout();
}

// maxHoldFiles: Files was open when the page went away and something is maximized (filesdrawer.js dockReopen): it stays away
// and Restore brings it back.
function maxHoldFiles() {
  if (!maximized) return;
  maxInfo = Object.assign({ half: null, files: null, pane: null }, maxInfo);
  if (!maxInfo.files) maxInfo.files = true;
  scheduleSaveLayout();
}

// maxKeyHint: the chord after a maximize button's word, " (Ctrl+Shift+Enter)".
function maxKeyHint() {
  return " (" + shortcutHint("pane.maximize", IS_MAC) + ")";
}

// currentMaximized: the `maximized` cell to actually honour right now. Mobile
// has no un-maximize control (the desktop .cell-bar's ❐ is hidden <=700px —
// see app.css), so a persisted maximized cell must not blank every other
// chip on that viewport; effectiveMaximized (mobileshell.js) is the pure
// decision, this just supplies it the live inputs. `maximized` itself is
// left untouched — desktop still restores it once the viewport widens back
// past the breakpoint, unless a session was opened in another pane meanwhile
// (setFocusedCell ends it). typeof-guarded because tabs.js is a classic script
// loaded before mobileshell.js (see index.html's script order).
function currentMaximized() {
  const isMobile = typeof mobileActive === "function" && mobileActive(window.innerWidth);
  if (typeof effectiveMaximized === "function") return effectiveMaximized(maximized, isMobile);
  return isMobile ? null : maximized;
}

// visibleSessionIds: the ids of the sessions on a pane that is on screen right now: the terminal of each
// shown cell (only the maximized one while a pane is maximized). An open page (Settings, Analytics, Audit)
// hides the grid, so then no session is visible. The attention chip and the chime use it (#177).
function visibleSessionIds() {
  const out = new Set();
  if (typeof currentPage === "function" && currentPage()) return out;
  const max = currentMaximized();
  for (const c of max ? [max] : cells) {
    if (halfOf(c) === "shell") continue; // the agent is behind its strip
    const t = cellTerminal(c);
    if (t && t.id) out.add(t.id);
  }
  return out;
}

// lookedAtIds: what the person is really looking at, for the unread mark (rowseen.js). Narrower than
// visibleSessionIds, which the chime and the attention chip use: the window has the focus, and the session itself
// is drawn, so not with a file viewer tab in front of its terminal (its Activity and Access views do count), nor with
// Files over the panes.
function lookedAtIds() {
  const out = new Set();
  if (document.hidden || !document.hasFocus()) return out;
  const dock = document.getElementById("drawer");
  if (dock && !dock.hidden && dock.dataset.max === "1") return out; // Files in Full mode covers every pane
  const shown = visibleSessionIds();
  const max = currentMaximized();
  for (const c of max ? [max] : cells) {
    const t = c.activeTab;
    if (t && t.kind === "terminal" && shown.has(t.id)) out.add(t.id);
  }
  return out;
}

function renderGrid() {
  const grid = document.getElementById("grid");
  // The phone's edge was crossed: a half is drawn on one side of it and not on the other.
  if (maximized && maximized._halfDrawn !== halfOf(maximized)) maximized.renderBody();
  const max = currentMaximized();
  grid.className = "cols-" + gridCols() + (max ? " maximized" : "");
  // Desktop with no tab anywhere: the empty state stands in for the panes.
  const empty = typeof desktopEmptyState === "function" ? desktopEmptyState() : null;
  if (empty) grid.classList.add("empty");
  const show = empty ? [] : max ? [max] : cells;
  grid.replaceChildren(...(empty ? [empty] : show.map((c) => c.el)));
  // `show`, not `cells`: with a pane maximized the others are NOT in the
  // document, and the renderBar sweep on the next line is a trap to copy —
  // restoring scroll on a detached element is a silent no-op.
  show.forEach((c) => c.activeTab?.onAttach?.());
  cells.forEach((c) => c.renderBar());
  requestAnimationFrame(fitAll);
  // The desktop drawer hangs below the focused pane's header, which just moved.
  if (typeof positionDrawer === "function") positionDrawer();
  if (typeof attnChipSync === "function") attnChipSync(true); // which sessions are on a pane changed
  if (typeof seenLooked === "function") seenLooked();
}

function fitAll() {
  const max = currentMaximized();
  const visible = max ? [max] : cells;
  visible.forEach((c) => {
    const t = halfOf(c) === "shell" ? c._dockShell() : c.activeTab; // never the half that is not on screen
    if (t && t.fit) t.fit();
  });
}

// applyCap sets the max window count (the 1/2/4 buttons). Lowering it below the
// current window count collapses the extra windows: their tabs move into the last
// kept cell (so "1" instantly stacks everything into one window).
function applyCap(n) {
  if (closePageHolds(() => applyCap(n))) return; // the layout the user just chose must be on screen
  cap = n;
  // The header's .layouts group (mobile) and the sidebar top's layout button (desktop, sidechrome.js).
  for (const b of document.querySelectorAll(".layouts button")) {
    b.classList.toggle("active", Number(b.dataset.cols) === n);
  }
  for (const b of document.querySelectorAll(".xlay")) xlayPaint(b, n);
  let files = null;
  while (cells.length > cap) {
    const extra = cells.pop();
    const keep = cells[cells.length - 1];
    if (!halfKeep(extra)) maxLeftKeep(extra, maxLeftTake(extra)); // its session goes behind keep's, as after a jump
    viewPark(extra);
    for (const t of extra.tabs) { t.onUpdate = () => keep.renderBar(); keep.tabs.push(t); }
    extra._moveShellsTo(keep, null); // docked shells fold in with their parents, sockets intact
    if (!keep.activeTab && keep.tabs.length) keep.activeTab = keep.tabs[0];
    if (maximized === extra) files = maxClear();
    if (focusedCell === extra) setFocusedCellRaw(keep);
    extra.tabs = []; // detach: do NOT dispose (tabs live on in `keep`)
    if (extra._ro) { extra._ro.disconnect(); extra._ro = null; } // the cell itself is gone
  }
  if (!cells.includes(focusedCell)) setFocusedCellRaw(cells[cells.length - 1] || null);
  ensureFirstCell();
  cells.forEach((c) => { c.renderBar(); c.renderBody(); });
  renderGrid();
  maxAlone(files);
  refreshSessions();
  scheduleSaveLayout();
  // Collapsing panes re-parks focus via setFocusedCellRaw, and the cell it lands
  // on can show a different tab than the one the tree is following.
  // Safe during restore, where applyPlan calls this before its own
  // setFocusedCell: a fresh TerminalTab has no cwd yet, and syncTreeToRoot
  // returns on !root BEFORE it writes lastSyncedKey, so it cannot poison
  // the follow-guard.
  syncFocusedTree();
  renderSteerRail();
}

// showAsIs: a session that has just been started again by hand is in front of a pane on the screen already: the pane gets the focus and the
// keyboard, and everything on it stays, a half that fills it and Activity too. Under Files in Full mode the file has the keyboard, as
// after a press on the row. False when it has to be opened, or waits for an answer, or is a shell that Files covers.
function showAsIs(tab) {
  const c = cells.find((x) => x.activeTab === tab);
  const max = currentMaximized();
  if (!c || (max && max !== c) || tabWaits(tab)) return false;
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return false;
  if (typeof currentPage === "function" && currentPage()) return false;
  const dock = document.getElementById("drawer");
  if (dock && !dock.hidden && dock.dataset.max === "1" && shellParentId(tab.id)) return false;
  if (typeof seenRelease === "function") seenRelease(tab.id); // as openTerminal does
  if (halfOf(c) !== "shell") c._dockFocus = false; // the agent was asked for, not the shell beside it
  setFocusedCell(c);
  c._focusShown();
  if (typeof dockTakeKeys === "function") dockTakeKeys();
  drawerBackLate(true); // edits that waited for this session are back
  return true;
}

// openTerminal auto-splits a new window per session up to `cap`; beyond the cap
// it stacks as a tab in the focused cell. (openFile always tabs into the focused
// cell: files never create a window.)
//
// opts.agent means "the agent must be on screen": a call to act on it (a notification, the attention chip, a saved prompt). Any other
// way back to a session shows it as it was left: the half or the pane that filled the screen, and Activity or Access. One that waits for
// an answer shows its agent however it is opened (tabWaits).
// opts.newPane means "give this session a pane of its own". A session already on
// screen is MOVED into a fresh window, tab and socket intact — never opened a
// second time. Two tabs for one session cannot both live: the server admits one
// subscriber and marks the older one superseded, so the pair would sit there
// evicting each other, and the lookups below (which stop at their first match)
// could only ever reach one of them. moveToOwnPane owns that path.
// openTerminal is the single chokepoint every "open or focus this session"
// caller funnels through (row tap, spawn success, "open in new pane"), so the
// mobile guard lives here — once — covering all three of its return points,
// rather than at each call site. A viewer tab never goes through openTerminal
// at all, so this guard naturally excludes it; openFile (below) carries the
// same mobile switch-to-Terminal-screen call on its own two return points
// instead (U1: a file's chip now lives in the same switcher a terminal's
// does, so opening one also switches screens).
// typeof-guarded because tabs.js is a classic script loaded before the mobile
// globals (mobileActive/setMobileScreen live in mobileshell.js/app.js).
function openTerminal(id, name, opts) {
  // A page hides the panes: showing a session closes it first, or does nothing if the page is kept.
  if (closePageHolds(() => openTerminal(id, name, opts))) return;
  if (typeof seenRelease === "function") seenRelease(id); // before a pane is activated below, which counts as looking
  opts = opts || {};
  if (opts.agent || opts.newPane || shellParentId(id) || tabWaits({ kind: "terminal", id })) filesGiveWay(shellParentId(id) || id);
  // One terminal, one place: a docked shell is already attached, in its dock.
  // placeShell finds where (a dock or a tab: those never share an id).
  const at = placeShell(paneShellModel(), id, null);
  const dc = at.action === "activate" ? cells[at.cellIndex] : null;
  if (dc && dc.dockTabs.has(id)) {
    if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) {
      // Mobile draws no dock: the shell becomes an ordinary tab of its pane
      // (v0.2.0), and the loop below focuses it like any other. A new pane tab
      // means a new chip: repaint now, as the new-tab path below does, not on
      // the next poll.
      dc.undockShell(id);
      refreshSessions();
    } else if (opts.newPane) {
      moveToOwnPane(dc, dc.dockTabFor(id));
      return;
    } else {
      setFocusedCell(dc);
      dc.activateShell(id);
      drawerBackLate();
      return;
    }
  }
  for (const c of cells) {
    const t = c.tabs.find((t) => t.kind === "terminal" && t.id === id);
    if (t) {
      if (opts.newPane) {
        moveToOwnPane(c, t);
        if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
        return;
      }
      const left = maxLeftTake(c); // before the focus moves there, which forgets it
      const back = focusedCell !== c;
      const aside = !!left && left.tab === t && !left.beside;
      setFocusedCell(c, aside);
      c.activate(t, { agent: opts.agent, back });
      if (left && maxReturn(c, left, opts.agent)) c._focusShown();
      drawerBackLate(!opts.agent);
      if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
      return;
    }
  }
  ensureFirstCell();
  let cell;
  if (opts.newPane) {
    if (cells.length < cap) { cell = new Cell(); cells.push(cell); } // new pane, as asked
    else { cell = focusedCell; showToast(PANE_LIMIT_MSG); }
  } else if (focusedCell && focusedCell.tabs.length === 0) cell = focusedCell; // fill the empty focused cell
  else if (cells.length < cap) { cell = new Cell(); cells.push(cell); } // auto-split a new window
  else cell = focusedCell;                                              // capped → stack as a tab
  setFocusedCell(cell);
  cell.addTab(new TerminalTab(id, name), { agent: opts.agent || opts.newPane });
  // A parent that comes in brings its dock: its running shells, at its kept side
  // and size (desktop; a no-op on the phone). A shell the phone opens as a tab
  // stays in its parent's dock, so a desktop width docks it again; one a desktop
  // opens as a tab of its own (Open in new pane, own pane) leaves it, so nothing
  // takes it back. A kept shell that is a pane tab is therefore always the phone's.
  cell.dockLinkedShells(id);
  const pid = shellParentId(id);
  if (pid) {
    // The phone changes nothing else that is kept: the dock's active shell stays
    // the one the desktop had (keptJoin would make this one active).
    const phone = typeof mobileActive === "function" && mobileActive(window.innerWidth);
    const st0 = shellDockOf(pid);
    shellDockPut(pid, phone ? Object.assign(keptJoin(st0, id), { active: (st0 && st0.active) || id }) : keptLeave(st0, id));
  }
  renderGrid();
  drawerBackLate(!opts.agent && !opts.newPane && !pid);
  refreshSessions();
  if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
}

// dockShellBesideParent shows shell session `s` ({id, name, parent_id}) beside
// its parent: docked in the pane that holds the parent, with `placement`
// ("below"/"right") when given, else that pane's own. A shell already open
// anywhere is only activated where it is (openTerminal), never attached twice.
// false, touching nothing, when no pane holds the parent: the caller decides.
function dockShellBesideParent(s, placement) {
  // The shell docks beside a pane a page would hide. Held: true ("shown"), so the callers' fallback does not also run; after
  // Discard it docks, or, with no pane holding the parent, opens the shell as a session of its own (every caller's fallback).
  if (closePageHolds(() => { if (!dockShellBesideParent(s, placement)) openTerminal(s.id, s.name); })) return true;
  const at = placeShell(paneShellModel(), s.id, s.parent_id || null);
  if (at.action === "own") return false;
  if (at.action === "activate") { openTerminal(s.id, s.name); return true; }
  const c = cells[at.cellIndex];
  // A dock hangs only under its parent's tab: a pane without it cannot take the
  // shell, and the caller's own fallback (open it as a session) must run.
  if (!c._parentTab(s.parent_id)) return false;
  filesGiveWay(s.parent_id);
  setFocusedCell(c);
  c.dockShell(s.id, s.name, s.parent_id);
  if (placement) c.setDockPlacement(placement);
  return true;
}

// moveToOwnPane moves an already-open terminal tab out of the cell it shares
// into a window of its own. The tab object is carried across untouched, so its
// WebSocket, scrollback and usage all survive the move.
//
// Two cases end without a new window, and neither is a failure worth inventing
// a new noise for: a tab that is alone in its cell already HAS its own pane, and
// at the pane cap there is no window to move into. Both leave the tab where it
// is and focus it, which is the honest outcome; only the capped one says so out
// loud, because that is the one the operator asked for and did not get.
function moveToOwnPane(from, tab) {
  // A docked shell (the shell bar's Own pane) takes the same path; only the
  // way out of `from` differs. The dock is not a tab, so "alone in its cell"
  // does not apply to it.
  const docked = from.dockTabFor(tab.id) === tab;
  const stay = () => { setFocusedCell(from); if (docked) from.activateShell(tab.id); else from.activate(tab, { agent: true }); };
  if (!docked && from.tabs.length === 1) { stay(); return; }
  if (cells.length >= cap) {
    stay();
    showToast(PANE_LIMIT_MSG);
    return;
  }
  // renderGrid shows only the maximized cell on desktop (`show = max ? [max]
  // : cells`, via currentMaximized() — see its comment for the mobile
  // exception), so a cell created while one is maximized never enters the
  // document — the tab this action just gave "its own pane" would disappear,
  // focused but unrendered. Giving the tab a pane of its own is the point of
  // this action, so drop out of maximized rather than block the request or
  // silently lose the tab; the operator can re-maximize afterwards.
  const was = maximized;
  const files = maxClear();
  if (was) was.renderBody(); // its hidden half and the strip, before the grid draws it beside the others
  const cell = new Cell();
  cells.push(cell);
  if (docked) {
    // Out of the dock, socket open, and out of its session's dock: a pane of its
    // own was asked for, so the parent's next opening leaves it there.
    const pid = tab._dockOf;
    from.detachShell(tab.id);
    shellDockPut(pid, keptLeave(shellDockOf(pid), tab.id));
  } else {
    // A parent's docked shells go where it goes.
    from._moveShellsTo(cell, tab.id);
    from.detachTab(tab);
  }
  cell.addTab(tab, { agent: true }); // re-points tab.onUpdate at its new cell
  setFocusedCell(cell);
  renderGrid();
  if (was) was._fitDock();
  if (files) drawerBack(files);
  filesOff(cell, tab.id);
  refreshSessions();
}

// opensInDock: on desktop every file opener (openFile, openBoxFile) lands in the Files dock; the phone has no dock.
// typeof-guarded like the other cross-script calls here: filesdrawer.js loads after this file.
function opensInDock() {
  return typeof dockOpenFile === "function" && !(typeof mobileActive === "function" && mobileActive(window.innerWidth));
}

// U1: opening a file switches the mobile shell to the Terminal screen, the
// same way openTerminal already does above (typeof-guarded — tabs.js loads
// before the mobile globals in mobileshell.js/app.js) — covering both
// branches below (already-open and newly-opened), since a file's chip now
// lives in the same #term-chips strip a terminal's does and there is no
// separate "viewer" screen to land on. renderMobileChips is likewise
// typeof-guarded and re-painted here rather than waiting for the next
// session poll, so a newly opened file's chip appears at once.
// opts = {line?, col?, view?, alt?, pick?, from?, fromDiffer?, differ?}: view "changes" opens (or flips an open tab to) the
// file's diff vs HEAD. A terminal link such as `x.go:12:5` carries its line.
// A new tab stores it (ViewerTab.pendingLine); an already-open one is told to
// reveal it. The viewer takes keyboard focus either way: every caller here (tree,
// palette, terminal link) is a user action. Layout restore builds its ViewerTabs
// directly and never comes through here.
//
// On desktop the file is not opened in a pane at all: it is a tab of the Files dock of
// the focused pane's session (filesdrawer.js dockOpenFile), where the dock's own
// strip and viewer take it. Everything below the desktop branch is the phone's, which
// has no dock and keeps its file in a pane, exactly as before.
function openFile(path, opts) {
  // Normalise BEFORE matching, on the same rule ViewerTab's constructor uses.
  // Comparing the raw argument meant "/home/u/./a.md" missed the tab already
  // showing "/home/u/a.md" and opened a second one carrying an identical path —
  // which the snapshot then stored twice and the next boot silently collapsed.
  if (typeof normalizePath === "function") path = normalizePath(path);
  if (opensInDock()) {
    dockOpenFile(dockOpenSid(), path, opts);
    return;
  }
  // opts.sid: the file is opened for that session (Open page), so it goes to the pane of its terminal: what a page pastes goes there,
  // and another session of the same folder may have the file open in its own.
  const home = opts && opts.sid ? cells.find((c) => (cellTerminal(c) || {}).id === opts.sid) || null : null;
  for (const c of home ? [home] : cells) {
    // !t.box: a box file at the same path is a different file (see openBoxFile).
    const t = c.tabs.find((t) => t.kind === "viewer" && !t.box && t.path === path);
    if (t) {
      setFocusedCell(c); c.activate(t);
      if (opts && opts.line && typeof t.revealLine === "function") t.revealLine(opts.line, opts.col);
      if (opts && opts.view === "changes" && typeof t.showChanges === "function") t.showChanges();
      if (opts && opts.view === "page" && typeof t.showPage === "function") { if (t.changes) t.leaveChanges(); t.showPage(true); }
      if (typeof closeDrawerFor === "function") closeDrawerFor(undefined, "files");
      if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
      if (typeof renderMobileChips === "function") renderMobileChips();
      t.focusReader();
      return;
    }
  }
  if (home) setFocusedCell(home);
  const cell = home || focusedCellOrCreate();
  const vopts = {};
  if (opts && opts.line) { vopts.line = opts.line; vopts.col = opts.col; }
  if (opts && opts.alt) vopts.alt = opts.alt; // a relative terminal link: viewer-tab.js looks in other checkouts on a 404 (#53)
  // A resolved terminal link (terminal-tab.js openResolved): the list of several files, where the file came from, and the
  // different versions other checkouts hold (viewer-tab.js, resolveOpenOpts). `from` "" is the main checkout: kept.
  if (opts) for (const k of ["pick", "from", "fromDiffer", "differ"]) if (opts[k] !== undefined) vopts[k] = opts[k];
  if (opts && opts.view === "changes") vopts.view = "changes"; // straight into the diff vs HEAD (a tree badge's click)
  const nt = new ViewerTab(path, Object.keys(vopts).length ? vopts : undefined);
  cell.addTab(nt);
  renderGrid();
  // Desktop: a file opened from the Files drawer opens in the pane UNDER the
  // drawer, so the drawer gets out of its way.
  if (typeof closeDrawerFor === "function") closeDrawerFor(undefined, "files");
  if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
  if (typeof renderMobileChips === "function") renderMobileChips();
  nt.focusReader();
}

// openReviewFile opens one file of a box/<branch> in the read-only viewer, in review mode (#405): the changes the branch made to it, or a
// card for a file with no text diff. q = {record?, profile?, branch, base, path, back?}: where the file is, what it is measured against
// and the selection "Back to review" reopens. It is a pane tab on desktop and on the phone (the Files dock shows host files, which a box
// branch's file is not), so it takes the path openFile's phone branch takes. The review panel closes. One tab per
// (repo, branch, path): a second click focuses it, keeps its way back current and reads the file again, so a branch that moved
// since shows its new diff, not the one the tab already held.
function openReviewFile(q) {
  if (!q || typeof q.path !== "string" || q.path === "" || typeof q.branch !== "string" || q.branch === "") return;
  // A full-page screen (Settings: the profile page lists what came home) hides the panes; it goes first.
  if (typeof closePageHolds === "function" && closePageHolds(() => openReviewFile(q))) return;
  if (typeof closeDialogFromUI === "function") closeDialogFromUI("handback-modal");
  // On a phone Settings is a modal in the top layer, so a viewer tab opened behind it is never seen. It closes first; its form is
  // left as it is (a closed dialog keeps its unsaved edits, and Settings opens on the same screen again).
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth) && typeof closeDialog === "function") closeDialog("settings-modal");
  const id = rvKey(q);
  let tab = null;
  let reused = false;
  for (const c of cells) {
    const t = c.tabs.find((x) => x.kind === "viewer" && x.id === id);
    if (t) { setFocusedCell(c); c.activate(t); t.review = q; tab = t; reused = true; break; }
  }
  if (!tab) {
    const cell = focusedCellOrCreate();
    tab = new ViewerTab(q.path, { review: q });
    cell.addTab(tab);
    renderGrid();
  }
  if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
  if (typeof renderMobileChips === "function") renderMobileChips();
  if (reused) tab.load(); // a new tab loads itself; a reused one reads the branch again
  tab.focusReader();
}

// repointViewer moves a viewer tab to another file (#53: a terminal link that
// was not found here but exists in another checkout). The tab's name, key and
// path change in place, so its position, focus and the line the link asked for
// stay. Says whether it did: when another tab already shows `path`, that one is
// focused at the same line and `tab` closes instead (a path is a tab's identity;
// two on one path would be stored twice and collapse at the next boot) —
// returns false then, and the caller must not touch `tab` again.
function repointViewer(tab, path, line) {
  if (typeof normalizePath === "function") path = normalizePath(path);
  // A dock viewer is a tab of the dock's state: its key and its stored path move with it (filesdrawer.js).
  if (typeof dockHasViewer === "function" && dockHasViewer(tab)) return dockRepointViewer(tab, path, line);
  const dup = cells.some((c) => c.tabs.some((t) => t !== tab && t.kind === "viewer" && !t.box && t.path === path));
  if (dup) {
    closeTabEverywhere(tab);
    openFile(path, line ? { line: line.line, col: line.col } : undefined);
    return false;
  }
  tab.path = path;
  tab.id = "view:" + path;
  tab.name = path.split("/").pop() || path;
  tab.changed(); // the toolbar's path label and the tab strip
  if (typeof scheduleSaveLayout === "function") scheduleSaveLayout();
  if (typeof syncFocusedTree === "function") syncFocusedTree();
  return true;
}

// openBoxFile opens (or focuses) a read-only viewer for a file inside a
// session's box — today the Playwright output dir. terminal-tab.js calls it
// through window.openBoxFile, typeof-guarded. Identical to openFile except for
// identity: a box tab is matched on (session, path), never on the path alone, so
// it cannot be mistaken for a host file at the same path or another box's.
function openBoxFile(sessionId, path, opts) {
  if (typeof normalizePath === "function") path = normalizePath(path);
  // Desktop: a tab of the dock of the session whose box holds the file (the terminal that printed the path).
  if (opensInDock()) {
    dockOpenFile(sessionId, path, { ...opts, box: sessionId });
    return;
  }
  for (const c of cells) {
    const t = c.tabs.find((t) => t.kind === "viewer" && t.box === sessionId && t.path === path);
    if (t) {
      setFocusedCell(c); c.activate(t);
      if (opts && opts.line && typeof t.revealLine === "function") t.revealLine(opts.line, opts.col);
      if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
      if (typeof renderMobileChips === "function") renderMobileChips();
      t.focusReader();
      return;
    }
  }
  const cell = focusedCellOrCreate();
  const nt = new ViewerTab(path, { box: sessionId, line: opts && opts.line, col: opts && opts.col });
  cell.addTab(nt);
  renderGrid();
  if (typeof mobileActive === "function" && typeof setMobileScreen === "function" && mobileActive(window.innerWidth)) setMobileScreen("terminal");
  if (typeof renderMobileChips === "function") renderMobileChips();
  nt.focusReader();
}

function closeTabEverywhere(tab) {
  // The desktop Files dock's viewers are in no cell (filesdrawer.js).
  if (tab && typeof dockHasViewer === "function" && dockHasViewer(tab)) { dockCloseViewer(tab); return; }
  for (const c of cells) {
    if (c.tabs.includes(tab)) { c.closeTab(tab); return; }
    if (tab && c.dockTabFor(tab.id) === tab) { c.removeShell(tab.id, true); return; } // closed by the user: stays closed
  }
}

function retitleTerminal(id, name) {
  for (const c of cells) {
    const t = c.tabs.find((t) => t.kind === "terminal" && t.id === id) || c.dockTabFor(id);
    if (t) t.setTitle(name);
  }
}

// terminalTabFor(id) → the TerminalTab showing a session, or null. Callers
// that must know whether THIS page still holds the session need the tab
// itself, because an evicted tab stays open while its socket is gone.
function terminalTabFor(id) {
  for (const c of cells) {
    const t = c.tabs.find((t) => t.kind === "terminal" && t.id === id) || c.dockTabFor(id);
    if (t) return t;
  }
  return null;
}

// paneHasTab: is session `id` in a pane's tabs, so that it can come to the front? A docked shell is not: its parent is in front.
function paneHasTab(id) {
  return cells.some((c) => c.tabs.some((t) => t.kind === "terminal" && t.id === id));
}

// closeTerminal(id) → close a session's terminal tab wherever it is (used by kill).
function closeTerminal(id) {
  for (const c of cells) {
    const t = c.tabs.find((t) => t.kind === "terminal" && t.id === id);
    if (t) { c.closeTab(t); return; }
    if (c.dockTabFor(id)) { c.removeShell(id); return; }
  }
}

// closeViewersFor closes viewer tabs showing a path that no longer exists, or no
// longer means what it did. Without it a deleted file keeps a tab rendering
// stale content whose ⤓ 404s, and a renamed one keeps a tab pointing nowhere.
// Matches the path itself and anything under it, so deleting a folder clears the
// tabs for every file it held.
function closeViewersFor(path) {
  if (!path) return;
  const prefix = path.replace(/\/+$/, "") + "/";
  const hit = (p) => p === path || (p && p.indexOf(prefix) === 0);
  for (const c of cells.slice()) {
    // !t.box: a host delete/rename says nothing about a file inside a box.
    for (const t of c.tabs.slice()) if (t.kind === "viewer" && !t.box && hit(t.path)) c.closeTab(t);
  }
  // The Files dock's tabs too, on the same rule, in every session.
  if (typeof dockForget === "function") dockForget(path);
}

// --- restore (see layout.js) -------------------------------------------------

// applyPlan rebuilds the grid from a reconciled snapshot: terminals and the
// files that were open beside them. Session names come from the live list, not
// the snapshot, so a session renamed since the last visit comes back under its
// current name.
function applyPlan(plan, sessions) {
  const nameOf = new Map((sessions || []).map((s) => [s.id, s.name || s.id]));
  cells.forEach((c) => c.dispose());
  cells = [];
  setFocusedCellRaw(null);
  maxClear();
  // A snapshot from before #431 held each pane's dock: its shells go to their own
  // parents' states (keptFromLegacy), for a parent that has none yet. A shell of a
  // parent that has ended goes nowhere.
  const legacy = keptFromLegacy(plan.cells.map((pc) => pc.dock).filter(Boolean), sessions);
  for (const [pid, st] of legacy) if (!shellDockOf(pid)) shellDockPut(pid, st);
  for (const pc of plan.cells) {
    const cell = new Cell();
    cells.push(cell);
    for (const t of pc.tabs) {
      // `restored: true` marks a tab nobody clicked for: see ViewerTab.load,
      // which closes it rather than parking a red error on a deleted path.
      // `box` rides along for a box viewer: if its session or file is gone, the
      // first read 404s and the restored tab closes itself like any dead file.
      if (t.path) cell.addTab(new ViewerTab(t.path, { scroll: t.scroll, restored: true, box: t.box }));
      else cell.addTab(new TerminalTab(t.id, nameOf.get(t.id)));
    }
    cell.activate(cell.tabs[pc.active] || cell.tabs[0]);
  }
  // applyCap first: it is what collapses extra panes if a snapshot ever holds
  // more of them than its own cap allows, and the focus below must be picked
  // from the cells that survive that.
  applyCap(plan.cap);
  // applyCap parks focus on the last cell, so clear it first: setFocusedCell
  // early-returns on an unchanged cell, and that would skip the tree sync.
  const target = cells[plan.focused] || cells[0];
  const max = plan.maximized == null ? null : cells[plan.maximized];
  setFocusedCellRaw(null);
  setFocusedCell(target);
  // Every restored session docks its shells (desktop). A kept shell the phone
  // left as a pane tab goes back into its dock, which may empty and remove its
  // pane: the focus and maximized pane above are references, not indexes.
  dockAllLinkedShells(sessions);
  (cells.includes(target) ? target : focusedCell)?.activeTab?.onShow?.(); // fit + keyboard focus land on the restored pane
  if (max && cells.includes(max)) maxRestore(max, plan.max);
}

// restoreLayout replays the boot snapshot against the live session list. Called
// once from boot; endRestore re-arms saving whether or not anything was restored.
// The finally matters: if building the grid throws, `restoring` must still clear,
// or every later layout change is silently never persisted.
function restoreLayout(sessions) {
  try {
    let saved = bootLayout;
    // Desktop: files that were open in panes are tabs of the dock of the session each pane shows. They are taken out of the
    // layout before it is reconciled (reconcileLayout then never sees a viewer), and put in the dock's own map, which
    // dockRestore has already filled from storage (restoreBoot runs it first). A pane with no terminal to restore (its session
    // is gone or has exited) is not restored, so its files are dropped with it (dockCellSid: null). The layout this boot
    // stores next has no viewers, so a migration runs once. The phone keeps its pane viewers.
    if (saved && saved.v === LAYOUT_V && opensInDock() && typeof dockFromLayout === "function") { // a layout reconcileLayout would refuse is left alone
      const placed = placedIds(sessions); // the set reconcileLayout restores terminals from, so a pane's session is chosen the same way
      const moved = dockFromLayout(saved, (i) => dockCellSid(saved.cells[i], placed));
      dockAdopt(moved.map);
      saved = moved.layout;
    }
    const plan = typeof reconcileLayout === "function" ? reconcileLayout(saved, sessions) : null;
    if (plan) applyPlan(plan, sessions);
    if (plan && plan.filesBack && typeof dockKeepOpen === "function") dockKeepOpen(); // hidden by a maximize that did not come back
  } finally {
    endRestore();
  }
}

// endRestore re-arms saving. `save` is false on the give-up path, where the
// session list could not be fetched: the grid is empty there only because we
// never restored it, and persisting that would delete the user's real layout.
function endRestore(save = true) {
  restoring = false;
  if (!save) { gaveUp = true; return; }
  scheduleSaveLayout(); // fold in whatever boot already built
}

// tabs.js needs a DOM and cannot be require()d, so nothing loads this under node;
// the guard keeps the house shape and lets a test that stubs the DOM reach the text.
if (typeof module !== "undefined" && module.exports) {
  module.exports = { PANE_LIMIT_MSG };
}
