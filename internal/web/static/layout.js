"use strict";

// Layout persistence: the grid (panes, the tabs in them — sessions and open
// files alike — the active tab per pane, focus, cap, maximized) is snapshotted
// to localStorage on every layout change and replayed on the next boot, so a
// refresh brings the console back as it was instead of an empty cell.
//
// Everything that decides *what* is stored or restored lives here as a pure
// function, so it is testable under `node --test`; tabs.js only wires it to the
// live model. Viewer tabs are stored too, with the offset they were read to, so
// a reload comes back to the same place in the same file. A path that no longer
// exists is not filtered here — it cannot be, this file does no I/O — the
// restored tab discovers it on its first read and closes itself.

const LAYOUT_KEY = "agent-box:layout";
const LAYOUT_V = 1;
const LAYOUT_MAX_CAP = 4;

// clampCap keeps a stored cap to a value the layout buttons can actually produce
// (1, 2 or 4). A cap of 3 would restore a window limit with no button lit, so
// anything else falls back to the boot default rather than to a phantom state.
const LAYOUT_CAPS = [1, 2, LAYOUT_MAX_CAP];
function clampCap(v) {
  const n = Math.round(Number(v));
  return LAYOUT_CAPS.includes(n) ? n : LAYOUT_MAX_CAP;
}

// A stored tab is either a terminal (its session id) or a viewer (its path plus
// how far down the file was read). A viewer of a file inside a session's box also
// carries that session's id as `box`: the path exists only in that box.
//
// tabKey identifies one across the snapshot: `t:<id>`, `v:<path>` or
// `b:<session>:<path>`. Paths compare as plain strings, which is safe only
// because ViewerTab normalizes its path in its constructor long before
// serializeLayout ever sees one — do NOT pull normalizePath in here, it would
// cost this file the purity that makes it testable under `node --test`.
//
// The box rule comes first: the same path as a host viewer is a different file,
// and must not collapse into (or be deduplicated against) it. A `box` that is not
// a non-empty string is ignored — a hand-edited snapshot degrades to a host
// viewer, as before, rather than failing.
function tabKey(t) {
  if (!t || typeof t !== "object") return null;
  if (typeof t.path === "string" && t.path && typeof t.box === "string" && t.box) return "b:" + t.box + ":" + t.path;
  if (typeof t.path === "string" && t.path) return "v:" + t.path;
  if (typeof t.id === "string" && t.id) return "t:" + t.id;
  return null;
}

// clampScroll keeps a stored offset to a finite, non-negative whole number of
// pixels: a snapshot is user-editable text, and NaN or -1 goes straight into
// scrollTop on the next boot. Also used by viewer-tab.js, which shares this
// scope — see the script order in index.html.
function clampScroll(v) {
  const n = Math.round(Number(v));
  return Number.isFinite(n) && n > 0 ? n : 0;
}

// savedScroll: the offset a viewer tab is stored at. A tab showing its diff vs
// HEAD stores where the FILE was read: the diff is not persisted, so the tab
// restores as the file and the diff's offset would mean nothing there.
function savedScroll(t) {
  return t.changes ? t.fileScroll : t.scroll;
}

// dockApi → the dock normaliser from shelldock.js. Resolved at call time so load
// order cannot matter: a browser global when the page loaded it first, a require
// under node.
function dockApi() {
  return typeof normalizeDock === "function" ? { normalizeDock } : require("./shelldock.js");
}

// maxApi → the stored form of what is maximized, from halfmax.js; resolved like dockApi.
function maxApi() {
  return typeof normalizeMax === "function" ? { normalizeMax, storedMax } : require("./halfmax.js");
}

// isPickPath: a path that belongs to a list of files for a name (viewerpath.js vpPickPath), not to a file. Such a tab is never
// stored and a stored one is dropped at restore: there is no list to come back to, and its path names nothing to read. The
// prefix is repeated here, not read from viewerpath.js, so this file stays loadable on its own (viewerpath.test.js pins them equal).
function isPickPath(p) {
  return typeof p === "string" && p.startsWith("pick:");
}

// storedTab → the entry written for a live tab, or null if it cannot be restored.
function storedTab(t) {
  if (!t) return null;
  // A review tab (#405) shows a file of a box branch: its path means nothing on the host, so it would come back as the host
  // file at that path. It is not restored.
  if (t.review) return null;
  if (t.kind === "viewer" && isPickPath(t.path)) return null;
  if (t.kind === "viewer" && t.path) {
    // `box` only when set: a host viewer's stored shape is unchanged, so old
    // snapshots and new ones stay interchangeable.
    if (typeof t.box === "string" && t.box) return { path: t.path, box: t.box, scroll: clampScroll(savedScroll(t)) };
    return { path: t.path, scroll: clampScroll(savedScroll(t)) };
  }
  if (t.kind === "terminal" && t.id) return { id: t.id };
  return null;
}

// serializeLayout builds the snapshot from the live model. `model.cells` are the
// grid cells, `model.focused` / `model.maximized` are cell references (or null);
// `model.max` is what is remembered of the maximized one (halfmax.js: which half
// fills it, what Restore brings back), stored as `max` only while one is maximized.
// Returns null when nothing restorable is left — no session AND no open file:
// the caller stores that as "no snapshot", so an emptied console reloads empty
// instead of into a stale grid.
function serializeLayout(model) {
  const cells = [];
  const newIndex = new Map(); // live cell -> index in the snapshot
  for (const c of model.cells || []) {
    // Keep the live tabs, not their stored form: the active index is found by
    // identity against the objects the grid holds.
    const kept = (c.tabs || []).filter((t) => storedTab(t) !== null);
    if (!kept.length) continue;
    const active = Math.max(0, kept.indexOf(c.activeTab));
    newIndex.set(c, cells.length);
    cells.push({ tabs: kept.map(storedTab), active });
  }
  if (!cells.length) return null;
  // No dock: since #431 a shell dock is the state of its parent session, kept
  // under its own key (shelldock.js), so this whole-grid snapshot, which every
  // page of the origin writes, can never undo one. reconcileLayout still reads
  // the `dock` a snapshot from before that holds; tabs.js moves it to the parents.
  const out = {
    v: LAYOUT_V,
    cap: clampCap(model.cap),
    focused: newIndex.has(model.focused) ? newIndex.get(model.focused) : 0,
    maximized: newIndex.has(model.maximized) ? newIndex.get(model.maximized) : null,
    cells,
  };
  if (out.maximized !== null && model.max) out.max = maxApi().storedMax(model.max);
  return out;
}

// placedIds → the ids a restore may reference: the listed sessions that keep their
// place. A session that has exited is still listed (with its final output) but is
// not brought back; "detached" is a running abduco session with nothing attached,
// which is exactly what a reload leaves behind, so it must count as running. One
// that CuliBox stopped (a reboot: `stopped`) waits to be opened again, in the place
// it had (#495).
function placedIds(sessions) {
  const out = new Set();
  for (const s of sessions || []) {
    if (!s || typeof s.id !== "string") continue;
    if (s.stopped !== true && (s.exited === true || s.status === "exited")) continue;
    out.add(s.id);
  }
  return out;
}

// reconcileLayout filters a stored snapshot against the live session list and
// returns a plan the grid can be rebuilt from, or null for "boot normally".
// Null covers every unusable input: absent, corrupt, wrong version, or nothing
// left after filtering. A malformed ENTRY is dropped rather than returned, so
// boot survives a hand-edited or half-written snapshot — which is only true as
// long as every entry leaves here in the shape its tabKey classification
// promised; see the note at the push below.
function reconcileLayout(saved, sessions) {
  if (!saved || typeof saved !== "object" || saved.v !== LAYOUT_V) return null;
  if (!Array.isArray(saved.cells)) return null;
  const live = placedIds(sessions);
  const seen = new Set(); // one session — or one file — cannot be open in two panes
  const cells = [];
  const kept = [];        // original index of each surviving cell
  const raw = [];         // each surviving cell's stored dock, settled after the tabs
  saved.cells.forEach((c, i) => {
    if (!c || !Array.isArray(c.tabs)) return;
    const activeKey = tabKey(c.tabs[c.active]);
    const tabs = [];
    for (const t of c.tabs) {
      const key = tabKey(t);
      if (!key || seen.has(key)) continue;
      if (key[0] !== "t" && isPickPath(t.path)) continue; // a list of files: nothing to come back to
      // A terminal is restorable only while its session has a place. A viewer has
      // nothing to check here — a path is not in the session list — so a file
      // deleted since the last visit is caught by the tab's own first read.
      if (key[0] === "t" && !live.has(t.id)) continue;
      seen.add(key);
      // Emit on the SAME discriminator tabKey classified with. Testing `t.path`
      // for truthiness here instead would let a corrupt entry carrying both keys
      // — `{id: "sess-1", path: 42}` — pass the terminal liveness check above and
      // then be emitted as a viewer, which applyPlan hands to `new ViewerTab(42)`
      // and which throws out of the restore, half-building the grid.
      if (key[0] === "b") tabs.push({ path: t.path, box: t.box, scroll: clampScroll(savedScroll(t)) });
      else tabs.push(key[0] === "v" ? { path: t.path, scroll: clampScroll(savedScroll(t)) } : { id: t.id });
    }
    if (!tabs.length) return;
    // Follow the active tab by identity: after dropping dead tabs its old index
    // points at a different tab. A dead active tab falls back to the first.
    const active = Math.max(0, tabs.findIndex((x) => tabKey(x) === activeKey));
    kept.push(i);
    cells.push({ tabs, active });
    raw.push(c.dock);
  });
  if (!cells.length) return null;
  // Docks come second. Only a snapshot from before #431 holds one (a pane's dock;
  // tabs.js moves its shells to their parents' states, keptFromLegacy). Every tab
  // of every cell has claimed its id by now, so an
  // id in both a dock and a tab — even a tab in a later cell — stays a tab. A
  // dock survives only with a running shell in it and a running terminal tab in
  // its cell to hang off; anything else in `dock` is garbage and is dropped.
  cells.forEach((cell, n) => {
    if (!cell.tabs.some((t) => !t.path)) return;
    const d = dockApi().normalizeDock(raw[n]);
    if (!d) return;
    const ids = d.ids.filter((id) => live.has(id) && !seen.has("t:" + id));
    if (!ids.length) return;
    ids.forEach((id) => seen.add("t:" + id));
    cell.dock = Object.assign(d, { ids, active: ids.includes(d.active) ? d.active : ids[0] });
  });
  const focused = kept.indexOf(saved.focused);
  // What was maximized. No `max` (a snapshot from before it) is a pane maximized as a whole. A `max` this version does not
  // know in full means "not maximized". Either way, a maximize that does not come back must not keep the Files dock it hid:
  // filesBack tells the caller to open it as after any other reload.
  const at = kept.indexOf(saved.maximized);
  const max = saved.max === undefined ? undefined : maxApi().normalizeMax(saved.max);
  const plan = {
    cap: clampCap(saved.cap),
    focused: focused < 0 ? 0 : focused,
    maximized: at < 0 || max === null ? null : at,
    cells,
  };
  if (plan.maximized !== null && max) plan.max = max;
  if (plan.maximized === null && saved.max && (saved.max.files === true || saved.max.paneFiles === true)) plan.filesBack = true;
  return plan;
}

// readLayout / writeLayout are the only storage touchpoints. Both swallow their
// errors: a browser with storage disabled must lose the feature, not the app.
function readLayout() {
  try { return JSON.parse(localStorage.getItem(LAYOUT_KEY) || "null"); }
  catch (_) { return null; }
}
function writeLayout(snapshot) {
  try {
    if (!snapshot) localStorage.removeItem(LAYOUT_KEY);
    else localStorage.setItem(LAYOUT_KEY, JSON.stringify(snapshot));
  } catch (_) {}
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { serializeLayout, reconcileLayout, readLayout, writeLayout, clampCap, clampScroll, tabKey, LAYOUT_KEY };
}
