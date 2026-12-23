"use strict";

// Files dock width policy: how wide the dock (explorer + editor) may be beside
// the terminals, what gives when the window is narrow, and when the dock must
// give up and open in Full mode. Pure arithmetic, no DOM. Classic script: the
// names below are browser globals used by app.js (so this loads before it);
// under node they are required.
//
// The order things give in, as the spec writes it:
//   1. the explorer folds to its icon strip, already where the editor would have under 80 columns beside it (#483),
//   2. the editor shrinks to its floor (the dock to editor floor + strip),
//   3. only then the terminals go from their comfortable width down to their
//      hard floor,
//   4. if even that does not fit, Full mode.
// The dock is therefore as wide as the shares ask for, held back so the
// terminals keep their comfort, and never below editor floor + strip: narrowing
// the window never makes it grow. dockLayout depends only on its arguments, so
// a window dragged narrow and wide again lands on the layout it started from.
//
// explorer is what the user chose with the fold button or the strip: "open" stands beside the editor as long as the dock
// holds both at their floors, "folded" stays a strip. Anything else is no choice: the layout decides by the 80 columns.
//
// treeOpen is the one transient input: the user clicked the folded explorer
// strip to open the column. A folded layout then asks for room for the column
// (tree minimum + splitter + editor floor) and takes it from the terminals
// first, down to their hard floor, because the spec says it pushes and never
// covers. A dock that already has that room opens it inside, and the terminals
// stay. It changes nothing when the explorer is not folded.

// The spec says "about 420" for the editor and "about 280" for a terminal and leaves the numbers to the build. Box ruling R12
// sets 400 and 270: the founder's own window (1280 px, two panes, sidebar open) leaves 983 px for the panes and the dock, and
// the spec's case is that it folds the explorer and never forces Full. 2 x 270 + 400 + 36 = 976 <= 983.
const DOCK_FLOORS = {
  termComfy: 360, // a terminal's comfortable width
  termFloor: 270, // its hard floor: Claude Code still works there, it wraps
  editor: 400, // the editor column's floor
  tree: 200, // an open explorer column's minimum
  strip: 36, // the folded explorer (an icon strip)
  split: 5, // the splitter between explorer and editor
};

// In Full mode the explorer's DEFAULT share (35% of the pane area, 400 to 486 px on the usual screens) is capped here: mockup B5
// draws about 260 px, and the editor is what the room is for. A share the user dragged is theirs and is not capped.
const DOCK_FULL_TREE_MAX = 300;

// With no dock width stored the editor follows the window (founder 2026-12-23, #483; it replaces a fixed 440 px, about 50
// columns of code). The dock is at least DOCK_EDITOR_DEFAULT + the explorer, and takes what the terminals have above
// DOCK_TERM_WANT each, until the editor is DOCK_EDITOR_MAX wide.
const DOCK_EDITOR_DEFAULT = 440;
const DOCK_EDITOR_WANT = 657; // 80 columns of code with the line numbers; under it the explorer folds by itself
const DOCK_EDITOR_MAX = 960; // about 115 columns: wider lines are the terminals' room
const DOCK_TERM_WANT = 580; // about 78 columns of a terminal
const DOCK_TREE_ONLY = 248; // the dock with no file open: only the tree
const DOCK_TREE_DEFAULT = 0.35; // the explorer's share of the dock
const DOCK_EDITOR_OPENED = 260; // the editor's least width beside an explorer opened from the strip

// dockNum: a share that is a finite number, else its default (null, junk).
function dockNum(v, dflt) {
  return typeof v === "number" && Number.isFinite(v) ? v : dflt;
}

// dockLayout: whole-pixel widths for the dock and its columns.
//   avail      the #layout width minus the sidebar (or rail) width; a fraction is floored
//   cols       pane columns: 1, or 2 for cols-2|3|4 (junk counts as 1)
//   dockShare  stored share of avail for the dock, or null: the width that follows the window (above)
//   treeShare  stored share of the dock for the explorer, or null: the explorer keeps its own px (treePx), so a wider dock is
//              a wider editor
//   explorerPx the explorer's width in px as the user dragged it, or null; it wins over treeShare (the older way it was stored)
//   treePx     the tree-only dock's stored width (dockTreeLayout), or null: the explorer stays as wide as it was
//              before the file opened
//   explorer   "open" | "folded" as the user chose, else null (see the header)
//   treeOpen   true when the user opened the explorer from its strip (see the header)
// -> {dockW, treeW, editorW, treeFolded, full}. When full is true nothing fits
// and the widths are 0: Full mode sizes the dock from the pane area, not from here.
function dockLayout(o) {
  const a = o || {};
  const F = DOCK_FLOORS;
  const avail = typeof a.avail === "number" && Number.isFinite(a.avail) ? Math.floor(a.avail) : 0;
  const cols = typeof a.cols === "number" && a.cols >= 1 ? Math.floor(a.cols) : 1;
  const none = { dockW: 0, treeW: 0, editorW: 0, treeFolded: false, full: true };
  const smallest = F.editor + F.strip; // editor floor + the folded explorer
  const unfoldAt = F.tree + F.split + F.editor; // the dock that holds an open explorer and the editor floor

  // The wanted dock, raised to the smallest usable one: a stored share that
  // would leave the editor under its floor is not honoured when space allows.
  const auto = dockNum(a.dockShare, null) === null;
  const ownTree = dockNum(a.treePx, DOCK_TREE_ONLY);
  // The default does not look at treeShare: the line between the editor and the explorer divides the dock, and a dock that
  // grew with it would run away from the pointer that drags it.
  const asked = auto ? DOCK_EDITOR_DEFAULT + F.split + ownTree : avail * a.dockShare;
  const want = Math.max(smallest, Math.round(asked));
  // Held back so the terminals keep their comfortable width, but never under
  // `smallest`: the terminals give in only after the dock has stopped shrinking.
  let dockW = Math.max(smallest, Math.min(want, avail - cols * F.termComfy));
  if (avail - dockW < cols * F.termFloor) return none;
  if (auto) {
    const most = DOCK_EDITOR_MAX + (a.explorer === "folded" ? F.strip : F.split + Math.round(ownTree));
    dockW = Math.max(dockW, Math.min(most, avail - cols * DOCK_TERM_WANT));
  }

  if (dockW >= unfoldAt) {
    const share = dockNum(a.treeShare, null) === null ? ownTree : dockW * a.treeShare;
    const split = dockSplit(dockW, Math.round(dockNum(a.explorerPx, share)), a);
    return { dockW, treeW: split.treeW, editorW: split.editorW, treeFolded: split.treeFolded, full: false };
  }
  if (a.treeOpen === true) {
    // The column pushes: it takes from the terminals, down to their floor.
    const wide = Math.min(avail - cols * F.termFloor, Math.max(dockW, unfoldAt));
    const editorW = wide - F.tree - F.split;
    if (editorW < DOCK_EDITOR_OPENED) return none;
    return { dockW: wide, treeW: F.tree, editorW, treeFolded: false, full: false };
  }
  return { dockW, treeW: F.strip, editorW: dockW - F.strip, treeFolded: true, full: false };
}

// dockSplit: how a width that holds the explorer's minimum and the editor's floor divides between them. `share` is the
// explorer's wanted px. By itself the explorer gives down to its minimum, then folds, to leave the editor DOCK_EDITOR_WANT; an
// explorer the user opened (explorer "open", or treeOpen from the strip) leaves it only its floor.
function dockSplit(width, share, a) {
  const F = DOCK_FLOORS;
  const byHand = a.explorer === "open" || a.treeOpen === true;
  const room = width - F.split - (byHand ? F.editor : DOCK_EDITOR_WANT);
  if (!byHand && (a.explorer === "folded" || room < F.tree)) return { treeW: F.strip, editorW: width - F.strip, treeFolded: true };
  const treeW = Math.min(Math.max(share, F.tree), room);
  return { treeW, editorW: width - treeW - F.split, treeFolded: false };
}

// dockTreeLayout: the dock while no file is open: only the tree, no editor column.
//   avail, cols  as for dockLayout
//   treePx       its stored width in px, or null for the default
//   treeOpen     true when the user opened it from its folded strip
// The same answer as dockLayout's, and never full: there is no editor whose floor could ask for the room. The tree gives down
// to its minimum while the terminals keep their comfortable width, then holds while they go to their floor, then folds.
// Opened from the strip it is drawn at its minimum however short the terminals are left: the user asked for it.
function dockTreeLayout(o) {
  const a = o || {};
  const F = DOCK_FLOORS;
  const avail = typeof a.avail === "number" && Number.isFinite(a.avail) ? Math.floor(a.avail) : 0;
  const cols = typeof a.cols === "number" && a.cols >= 1 ? Math.floor(a.cols) : 1;
  const w = Math.max(F.tree, Math.min(Math.round(dockNum(a.treePx, DOCK_TREE_ONLY)), avail - cols * F.termComfy));
  const fold = avail - w < cols * F.termFloor && a.treeOpen !== true;
  const dockW = fold ? F.strip : w;
  return { dockW, treeW: dockW, editorW: 0, treeFolded: fold, full: false };
}

// dockFullLayout: the same split for Full mode, where the dock is the whole pane area and shares it with
// nothing, so there is no dock width to decide, only how that width divides.
//   width      the pane area's width; a fraction is floored
//   treeShare  stored share of it for the explorer, or null for the default
//   explorerPx its width in px as the user dragged it, or null; it wins over treeShare
//   explorer   "open" | "folded" as the user chose, else null
//   treeOpen   true when the user opened the explorer from its strip
// -> {treeW, editorW, treeFolded}, divided as dockSplit says; a width that was never dragged is at most
// DOCK_FULL_TREE_MAX. A width that does not hold both at their floors folds the explorer to the strip; treeOpen then opens it at its minimum however short the editor is left, because in Full mode there is
// nothing left to give.
function dockFullLayout(o) {
  const a = o || {};
  const F = DOCK_FLOORS;
  const width = typeof a.width === "number" && Number.isFinite(a.width) ? Math.max(0, Math.floor(a.width)) : 0;
  if (width >= F.tree + F.split + F.editor) {
    const dragged = typeof a.treeShare === "number" && Number.isFinite(a.treeShare);
    const share = dragged ? Math.round(width * a.treeShare) : Math.min(Math.round(width * DOCK_TREE_DEFAULT), DOCK_FULL_TREE_MAX);
    return dockSplit(width, Math.round(dockNum(a.explorerPx, share)), a);
  }
  if (a.treeOpen === true) return { treeW: F.tree, editorW: Math.max(0, width - F.tree - F.split), treeFolded: false };
  return { treeW: F.strip, editorW: Math.max(0, width - F.strip), treeFolded: true };
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { DOCK_FLOORS, DOCK_FULL_TREE_MAX, DOCK_EDITOR_DEFAULT, DOCK_EDITOR_WANT, DOCK_EDITOR_MAX, DOCK_TERM_WANT, DOCK_TREE_ONLY, dockLayout, dockTreeLayout, dockFullLayout };
}
