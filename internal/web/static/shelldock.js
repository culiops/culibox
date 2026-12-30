"use strict";

// Shell dock: a pane can carry a strip of companion shells docked below or to
// the right of its parent terminal. A dock is {placement, ids, active, ratio} —
// ids are session ids in tab order, `active` is the one shown, `ratio` the share
// of the pane the dock takes. Pure decisions, no DOM and no I/O. Classic script:
// the names below are browser globals used by layout.js and tabs.js (so this
// loads before both); under node they are required.
//
// Every function returns a new dock and leaves its input alone, so a caller can
// compare before and after and a stored snapshot is never edited by accident.

const DOCK_PLACEMENTS = ["below", "right"];
const DOCK_RATIO_DEFAULT = 0.4;
const DOCK_RATIO_MIN = 0.2;
const DOCK_RATIO_MAX = 0.8;

function newDock() {
  return { placement: "below", ids: [], active: null, ratio: DOCK_RATIO_DEFAULT };
}

// clampDockRatio keeps a stored ratio inside what the splitter can draw. NaN or
// anything that is not a number (a hand-edited snapshot: "x", null) is the default.
function clampDockRatio(r) {
  if (typeof r !== "number" || Number.isNaN(r)) return DOCK_RATIO_DEFAULT;
  return Math.min(DOCK_RATIO_MAX, Math.max(DOCK_RATIO_MIN, r));
}

function dockPlacementOf(p) {
  return DOCK_PLACEMENTS.includes(p) ? p : "below";
}

function dockSetPlacement(dock, p) {
  return Object.assign({}, dock, { placement: dockPlacementOf(p) });
}

// dockAdd appends an id that is not there yet; either way it becomes the active one.
function dockAdd(dock, id) {
  const d = dock || newDock();
  const ids = d.ids.includes(id) ? d.ids.slice() : d.ids.concat([id]);
  return Object.assign({}, d, { ids, active: id });
}

// dockRemove returns null when the dock empties — the caller then drops the dock
// from its cell. Removing the active id hands "active" to the left neighbour, or
// the right one when it was first; removing any other id leaves it alone.
function dockRemove(dock, id) {
  if (!dock) return null;
  const at = dock.ids.indexOf(id);
  if (at < 0) return dock;
  const ids = dock.ids.filter((x) => x !== id);
  if (!ids.length) return null;
  const active = dock.active === id ? ids[Math.max(0, at - 1)] : dock.active;
  return Object.assign({}, dock, { ids, active });
}

// normalizeDock turns anything a snapshot may hold into a well-formed dock, or
// null when there is nothing to keep. It never throws: ids that are not
// non-empty strings and repeats are dropped, placement and ratio fall back to
// their defaults, and `active` falls back to the first id.
function normalizeDock(raw) {
  if (!raw || typeof raw !== "object" || !Array.isArray(raw.ids)) return null;
  const ids = [];
  for (const id of raw.ids) {
    if (typeof id === "string" && id && !ids.includes(id)) ids.push(id);
  }
  if (!ids.length) return null;
  return {
    placement: dockPlacementOf(raw.placement),
    ids,
    active: ids.includes(raw.active) ? raw.active : ids[0],
    ratio: clampDockRatio(raw.ratio),
  };
}

// placeShell decides where a shell session is shown, given the grid
// (model.cells, each with `tabs` and an optional `dock`). A terminal must be
// attached in exactly one place, so a shell already open — docked or as a tab —
// is only activated. Otherwise it docks into the pane that holds its parent; with
// no such pane the caller opens the parent first, or gives the shell its own
// pane (cellIndex -1: there is no cell to point at).
function placeShell(model, shellId, parentId) {
  const cells = (model && model.cells) || [];
  const holds = (c, id) => (c.tabs || []).some((t) => t && t.kind !== "viewer" && t.id === id);
  for (let i = 0; i < cells.length; i++) {
    const c = cells[i];
    if (!c) continue;
    if ((c.dock && Array.isArray(c.dock.ids) && c.dock.ids.includes(shellId)) || holds(c, shellId)) {
      return { action: "activate", cellIndex: i };
    }
  }
  for (let i = 0; i < cells.length; i++) {
    if (cells[i] && parentId && holds(cells[i], parentId)) return { action: "dock", cellIndex: i };
  }
  return { action: "own", cellIndex: -1 };
}

// dockRatioFromPointer: the dock's share of the pane while its splitter is
// dragged. `rect` is the pane body's box; the dock sits at its bottom ("below")
// or right edge, so the share is the distance from the pointer to that edge.
// Rounded to 1/1000 so a stored snapshot carries no float noise, and clamped
// like any stored ratio. A pane with no size answers the default, never NaN.
function dockRatioFromPointer(placement, rect, x, y) {
  if (!rect) return DOCK_RATIO_DEFAULT;
  const right = dockPlacementOf(placement) === "right";
  const span = right ? rect.width : rect.height;
  if (!(span > 0)) return DOCK_RATIO_DEFAULT;
  const r = right ? (rect.left + rect.width - x) / span : (rect.top + rect.height - y) / span;
  return clampDockRatio(Math.round(r * 1000) / 1000);
}

// shellSpawnRoute: where "+ Shell" puts the new shell. Desktop docks it
// "below" (the default, also for anything unknown) or "right" of its parent,
// or gives it its "own" pane; mobile draws no dock, so there it is a "tab",
// exactly as before docks existed. An unlinked shell (`linked` false: the
// server found nothing alive for it to belong to) has no parent to dock
// beside, so below/right open it as a plain "tab" in the asking pane.
//
// "dock" names no side: the shell docks at the side its session's dock already
// has, which is "below" only when nothing is kept for it (#431). The shortcut,
// the palette's "+ Shell below", the dock's "+" and the pane header's + Shell
// use it, so none of them ever flips an existing dock.
function shellSpawnRoute(placement, mobile, linked = true) {
  if (mobile) return "tab";
  if (placement === "own") return "own";
  if (!linked) return "tab";
  return placement === "dock" ? "dock" : dockPlacementOf(placement);
}

// --- one dock state per parent session (#431) ---------------------------------
// The dock belongs to the session whose shells it holds, not to the pane that
// draws it: a pane draws the state of the session in its front tab. The state is
// kept in the browser only, under its own key, one entry per parent session:
//
//   {placement, ratio, active, hidden, ids, closed, half?, halfFiles?}
//
// `half` is there while the session is behind another tab of its pane and one half,
// "agent" or "shell", filled the pane when it was left (keptHalf).
// `ids` are the shells that belong in the dock, in tab order (a shell the phone
// shows as a tab stays in: a wider window docks it again). `closed` are shells
// whose view the user closed from the dock: they are not docked again when the
// parent opens, until the user opens one of them again. An entry with no ids
// still keeps the side, size and Hide for the session's next dock.

const SHELL_DOCKS_KEY = "agent-box:shellDocks";
const SHELL_DOCKS_V = 1;
const SHELL_DOCK_MAX = 20; // shells, and closed marks, per session: a stored entry stays small

function newKept() {
  return { placement: "below", ratio: DOCK_RATIO_DEFAULT, active: null, hidden: false, ids: [], closed: [] };
}

// keptIds: a stored id list made safe: non-empty strings, no repeats, the newest SHELL_DOCK_MAX.
function keptIds(a) {
  const out = [];
  if (Array.isArray(a)) for (const id of a) if (typeof id === "string" && id && !out.includes(id)) out.push(id);
  return out.slice(-SHELL_DOCK_MAX);
}

// normalizeKept turns anything a stored entry may hold into a well-formed state,
// or null when it is not an object. Never throws. A shell is never both in the
// dock and closed (the dock wins), and `active` is one of the ids (else the first).
function normalizeKept(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const ids = keptIds(raw.ids);
  const st = {
    placement: dockPlacementOf(raw.placement),
    ratio: clampDockRatio(raw.ratio),
    active: ids.includes(raw.active) ? raw.active : ids[0] || null,
    hidden: raw.hidden === true,
    ids,
    closed: keptIds(raw.closed).filter((id) => !ids.includes(id)),
  };
  return keptHalf(st, raw.half, raw.halfFiles === true);
}

// keptHalf: the state with the half that fills the pane when its session comes back to the front ("agent" or "shell"; anything else:
// both show), and whether Files stood beside that half. Returns a new state.
function keptHalf(st, half, files) {
  const s = Object.assign({}, st);
  delete s.half;
  delete s.halfFiles;
  if (half === "agent" || half === "shell") {
    s.half = half;
    if (files) s.halfFiles = true;
  }
  return s;
}

// keptJoin: shell `id` is in the dock (appended when new) and is the active one;
// a closed mark on it goes. `st` may be null: nothing kept yet. Returns a new state.
// The live list is never trimmed (a shell dropped from it would stay attached and
// never be drawn); normalizeKept bounds the stored copy.
function keptJoin(st, id) {
  const s = st || newKept();
  const ids = s.ids.includes(id) ? s.ids.slice() : s.ids.concat([id]);
  return Object.assign({}, s, { ids, active: id, closed: s.closed.filter((x) => x !== id) });
}

// keptLeave: shell `id` leaves the dock. The active one hands over to its left
// neighbour, or the right one when it was first; side, size and Hide stay for the
// next dock. `closed`: the user closed it from the dock, so it is remembered.
function keptLeave(st, id, closed) {
  if (!st) return st;
  const at = st.ids.indexOf(id);
  const ids = st.ids.filter((x) => x !== id);
  const active = at >= 0 && st.active === id ? ids[Math.max(0, at - 1)] || null : st.active;
  const marks = closed ? st.closed.filter((x) => x !== id).concat([id]).slice(-SHELL_DOCK_MAX) : st.closed.slice();
  return Object.assign({}, st, { ids, active, closed: marks });
}

// shellRuns: a listed session that has not ended (exited, or stopped by a reboot).
function shellRuns(s) {
  return !!s && s.exited !== true && s.status !== "exited" && s.stopped !== true;
}

// keptMembers: the shells that dock beside parent `pid` when it opens. The kept
// ids that still run, or that a reboot stopped (they wait to be opened again), and
// are linked to it (the server's parent_id), in kept order, then its other running
// linked shells in session-list order. A shell closed from the dock is skipped, and so is one this browser never docked that
// something else is showing (`attached`: another page, the phone): docking it
// would take it over, since a session has one viewer.
function keptMembers(st, pid, sessions) {
  const linked = [];
  const stopped = [];
  const busy = new Set();
  const p = (sessions || []).find((s) => s && s.id === pid);
  for (const s of sessions || []) {
    if (!s || typeof s.id !== "string" || s.parent_id !== pid || !(shellRuns(s) || s.stopped === true)) continue;
    if (p && p.seat && s.parent_seat && p.seat !== s.parent_seat) continue; // that number is another session's now
    (shellRuns(s) ? linked : stopped).push(s.id);
    if (s.attached === true) busy.add(s.id);
  }
  const first = st ? st.ids.filter((id) => linked.includes(id) || stopped.includes(id)) : [];
  const closed = st ? st.closed : [];
  return first.concat(linked.filter((id) => !first.includes(id) && !closed.includes(id) && !busy.has(id)));
}

// storedKeptMap: the stored text's map of parent id -> raw entry, or an empty
// one for anything else (absent, corrupt, another version). A null-prototype
// object: a key named "__proto__" is an entry like any other.
function storedKeptMap(raw) {
  let o = null;
  try { o = JSON.parse(raw || "null"); } catch (_) { o = null; }
  const out = Object.create(null);
  if (!o || typeof o !== "object" || o.v !== SHELL_DOCKS_V || !o.s || typeof o.s !== "object" || Array.isArray(o.s)) return out;
  for (const k of Object.keys(o.s)) {
    const n = normalizeKept(o.s[k]);
    if (k && n) out[k] = n;
  }
  return out;
}

// parseShellDocks: the stored text -> Map of parent id -> state, read at boot once
// the session list is known. A parent that is not listed is gone and so is its
// entry; shells that are not listed leave its ids and closed marks. A listed
// parent that has ended keeps its entry (a restart moves it to the new id).
function parseShellDocks(raw, sessions) {
  const listed = new Set();
  for (const s of sessions || []) if (s && typeof s.id === "string") listed.add(s.id);
  const stored = storedKeptMap(raw);
  const out = new Map();
  for (const pid of Object.keys(stored)) {
    if (!listed.has(pid)) continue;
    const st = stored[pid];
    out.set(pid, normalizeKept(Object.assign({}, st, { ids: st.ids.filter((id) => listed.has(id)), closed: st.closed.filter((id) => listed.has(id)) })));
  }
  return out;
}

// shellDocksText: what to store. Starts from what is stored NOW (another page of
// the same browser may have written it since this one booted) and replaces only
// the sessions this page changed (`dirty`): from `map`, or removed when the map
// has none. Two pages changing different sessions both keep their changes; the
// same session on both is last-write-wins.
function shellDocksText(storedRaw, map, dirty) {
  const out = storedKeptMap(storedRaw);
  for (const pid of dirty || []) {
    const st = map && map.get(pid);
    const n = st ? normalizeKept(st) : null;
    if (n) out[pid] = n; else delete out[pid];
  }
  return JSON.stringify({ v: SHELL_DOCKS_V, s: out });
}

// keptFromLegacy: before #431 a dock was stored on its pane in the layout
// snapshot. `docks` are those (reconcileLayout's plan cells' `dock`); each shell
// goes to the state of its own parent, with the pane dock's side, size and active
// shell, when the shell and its parent both still run. A shell of an ended
// parent, or of none, goes nowhere: it is never hung under another session.
function keptFromLegacy(docks, sessions) {
  const byId = new Map();
  for (const s of sessions || []) if (s && typeof s.id === "string") byId.set(s.id, s);
  const out = new Map();
  for (const raw of docks || []) {
    const dock = normalizeDock(raw);
    if (!dock) continue;
    for (const id of dock.ids) {
      const s = byId.get(id);
      const pid = s && s.parent_id;
      if (!shellRuns(s) || !pid || !shellRuns(byId.get(pid))) continue;
      const st = out.get(pid) || Object.assign(newKept(), { placement: dock.placement, ratio: dock.ratio });
      const ids = st.ids.includes(id) ? st.ids : st.ids.concat([id]);
      out.set(pid, Object.assign({}, st, { ids, active: dock.active === id || !st.active ? id : st.active }));
    }
  }
  return out;
}

// readShellDocks / writeShellDocks are the only storage touchpoints. Both swallow
// their errors: storage turned off loses the memory, never the page.
function readShellDocks() {
  try { return localStorage.getItem(SHELL_DOCKS_KEY); } catch (_) { return null; }
}
function writeShellDocks(text) {
  try { localStorage.setItem(SHELL_DOCKS_KEY, text); } catch (_) {}
}

// revealPlan: what a click on a shell's sidebar row does. "open" = the plain
// openTerminal path (it activates a shell already open, in its dock or tab,
// and never attaches twice); "dock" = dock it in the pane holding `parent`;
// "open-parent" = open the parent first (or bring its tab to the front), then
// dock beside it. An ended parent that is not on screen is not reopened just
// to hang a shell off it.
//
// A dock belongs to its parent session and is drawn only while the parent's tab
// is the pane's front tab (#431). So a shell that docks, or is docked, in the
// pane holding its parent brings the parent's tab to the front whenever another
// tab (model cell `active`) is there. `dock.ids` is every shell docked in the
// pane, under any parent: tabs.js paneShellModel.
function revealPlan(model, shellId, parent, mobile) {
  if (mobile || !parent) return "open";
  const at = placeShell(model, shellId, parent.id);
  if (at.action === "own") return parent.exited ? "open" : "open-parent";
  const c = model.cells[at.cellIndex];
  const docks = at.action === "dock" || !!(c.dock && Array.isArray(c.dock.ids) && c.dock.ids.includes(shellId));
  const holdsParent = (c.tabs || []).some((t) => t && t.kind !== "viewer" && t.id === parent.id);
  const behind = !(c.active && c.active.kind !== "viewer" && c.active.id === parent.id);
  if (docks && holdsParent && behind) return "open-parent";
  return at.action === "activate" ? "open" : "dock";
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = {
    DOCK_PLACEMENTS, newDock, dockAdd, dockRemove, dockSetPlacement, clampDockRatio, normalizeDock, placeShell, dockRatioFromPointer, shellSpawnRoute, revealPlan,
    SHELL_DOCKS_KEY, newKept, normalizeKept, keptHalf, shellRuns, keptJoin, keptLeave, keptMembers, storedKeptMap, parseShellDocks, shellDocksText, keptFromLegacy, readShellDocks, writeShellDocks,
  };
}
