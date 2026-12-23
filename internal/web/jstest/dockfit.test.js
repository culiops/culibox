// internal/web/jstest/dockfit.test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const { DOCK_FLOORS, DOCK_FULL_TREE_MAX, DOCK_EDITOR_DEFAULT, DOCK_EDITOR_WANT, DOCK_EDITOR_MAX, DOCK_TERM_WANT, DOCK_TREE_ONLY, dockLayout, dockTreeLayout, dockFullLayout } = require("../static/dockfit.js");

const F = DOCK_FLOORS;
const MIN_DOCK = F.editor + F.strip; // the smallest usable dock: editor floor + the folded explorer strip

// The spec gives "about 420" for the editor and "about 280" for the terminal and leaves the numbers to the build; box ruling R12
// sets 400 and 270 so that the founder's own window (1280 px, 2 panes, sidebar open: 983 px for the panes and the dock) folds the
// explorer instead of forcing Full: 2 x 270 + 400 + 36 = 976 <= 983.
test("DOCK_FLOORS are the spec's values as ruling R12 set them (editor 400, terminal floor 270)", () => {
  assert.deepEqual(F, { termComfy: 360, termFloor: 270, editor: 400, tree: 200, strip: 36, split: 5 });
});

// --- nothing stored: the editor's width follows the window (#483, founder 2026-12-23; it replaces a fixed 440 px) -------

test("the numbers: 80 columns of code, no more than about 115, and a terminal of about 78 columns before the editor takes more", () => {
  assert.deepEqual([DOCK_EDITOR_DEFAULT, DOCK_EDITOR_WANT, DOCK_EDITOR_MAX, DOCK_TERM_WANT, DOCK_TREE_ONLY], [440, 657, 960, 580, 248]);
});

test("nothing stored, 1440 (1143 for the pane and the dock): the explorer folds, the editor has 80 columns, the terminal keeps its width", () => {
  assert.deepEqual(dockLayout({ avail: 1143, cols: 1 }), { dockW: 693, treeW: F.strip, editorW: 657, treeFolded: true, full: false });
});

test("nothing stored, 1920: one pane has the explorer open beside a 790 px editor; two panes fold it and keep their own width", () => {
  assert.deepEqual(dockLayout({ avail: 1623, cols: 1 }), { dockW: 1043, treeW: 248, editorW: 790, treeFolded: false, full: false });
  assert.deepEqual(dockLayout({ avail: 1623, cols: 2 }), { dockW: 693, treeW: F.strip, editorW: 657, treeFolded: true, full: false });
});

test("nothing stored, 2560: the editor stops at its widest and the pane has the rest", () => {
  assert.deepEqual(dockLayout({ avail: 2263, cols: 1 }), { dockW: 1213, treeW: 248, editorW: DOCK_EDITOR_MAX, treeFolded: false, full: false });
  assert.equal(dockLayout({ avail: 3000, cols: 1 }).dockW, 1213);
});

test("nothing stored: the editor's extra room is only what the terminals have above their wanted width", () => {
  for (const cols of [1, 2]) for (let avail = 900; avail <= 3200; avail += 11) {
    const r = dockLayout({ avail, cols });
    if (r.full || r.dockW <= DOCK_EDITOR_DEFAULT + F.split + DOCK_TREE_ONLY) continue;
    assert.ok(avail - r.dockW >= cols * DOCK_TERM_WANT, JSON.stringify({ avail, cols, r }));
  }
});

test("the explorer gives its width down to its minimum before it folds, and folds exactly under 862", () => {
  const at = (dockW, o) => dockLayout(Object.assign({ avail: 2000, cols: 1, dockShare: dockW / 2000 }, o));
  assert.deepEqual(at(910), { dockW: 910, treeW: 248, editorW: 657, treeFolded: false, full: false });
  assert.deepEqual(at(880), { dockW: 880, treeW: 218, editorW: 657, treeFolded: false, full: false });
  assert.deepEqual(at(862), { dockW: 862, treeW: F.tree, editorW: 657, treeFolded: false, full: false });
  assert.deepEqual(at(861), { dockW: 861, treeW: F.strip, editorW: 825, treeFolded: true, full: false });
});

test("explorer: open by hand it stays open beside a narrower editor, down to the editor's floor; folded by hand it stays folded", () => {
  assert.deepEqual(dockLayout({ avail: 1143, cols: 1, explorer: "open" }), { dockW: 693, treeW: 248, editorW: 440, treeFolded: false, full: false });
  assert.equal(dockLayout({ avail: 1000, cols: 1, explorer: "open" }).editorW, F.editor);
  assert.equal(dockLayout({ avail: 960, cols: 1, explorer: "open" }).treeFolded, true, "600 holds no explorer: it never pushes the terminals by itself");
  assert.deepEqual(dockLayout({ avail: 1623, cols: 1, explorer: "folded" }), { dockW: 996, treeW: F.strip, editorW: DOCK_EDITOR_MAX, treeFolded: true, full: false });
  for (const junk of [null, undefined, "", "x", true, 1]) assert.deepEqual(dockLayout({ avail: 1143, cols: 1, explorer: junk }), dockLayout({ avail: 1143, cols: 1 }));
});

test("a stored dock width: the explorer keeps its own width, so a wider dock is a wider editor", () => {
  const at = (dockShare) => dockLayout({ avail: 2000, cols: 1, dockShare });
  assert.deepEqual([at(0.5).treeW, at(0.6).treeW, at(0.6).editorW - at(0.5).editorW], [248, 248, 200]);
  assert.equal(dockLayout({ avail: 2000, cols: 1, dockShare: 0.6, treePx: 300 }).treeW, 300);
});

test("the explorer's own px win over a share, and do not move the dock", () => {
  assert.deepEqual(dockLayout({ avail: 1660, cols: 1, explorerPx: 300, treeShare: 0.5 }), { dockW: 1080, treeW: 300, editorW: 775, treeFolded: false, full: false });
  assert.equal(dockLayout({ avail: 1660, cols: 1, dockShare: 0.8, explorerPx: 300 }).treeW, 300);
  assert.equal(dockFullLayout({ width: 1440, explorerPx: 420 }).treeW, 420);
});

test("the tree beside the file is as wide as the user made it on its own", () => {
  assert.deepEqual(dockLayout({ avail: 1143, cols: 1, treePx: 300, explorer: "open" }), { dockW: 745, treeW: 300, editorW: 440, treeFolded: false, full: false });
});

test("nothing stored: the editor gives down to its 400 floor before the pane drops below its comfortable width", () => {
  assert.deepEqual(dockLayout({ avail: 1020, cols: 1, explorer: "open" }), { dockW: 660, treeW: 248, editorW: 407, treeFolded: false, full: false });
});

test("the line between editor and tree follows the pointer with no dock width stored: the dock keeps its width", () => {
  const at = (treeShare) => dockLayout({ avail: 1660, cols: 1, treeShare, explorer: "open" });
  const start = dockLayout({ avail: 1660, cols: 1 });
  assert.equal(start.dockW, 1080);
  for (const px of [210, 260, 288, 500]) {
    const r = at(px / start.dockW); // the share the drag computes, against the dock as it was at the press
    assert.equal(r.dockW, 1080, "the terminals do not move");
    assert.equal(r.treeW, px);
  }
  assert.deepEqual([at(0.7).dockW, at(0.7).editorW], [1080, F.editor], "and it stops where the editor is at its floor");
});

// --- tree only ------------------------------------------------------------------------------------------------------

test("tree only: 248 by default, or the width the user gave it", () => {
  assert.deepEqual(dockTreeLayout({ avail: 1190, cols: 1 }), { dockW: 248, treeW: 248, editorW: 0, treeFolded: false, full: false });
  assert.equal(dockTreeLayout({ avail: 1190, cols: 1, treePx: 320 }).dockW, 320);
});

test("tree only: it shrinks to its minimum, then folds to the strip, and never forces Full mode", () => {
  assert.equal(dockTreeLayout({ avail: 950, cols: 2 }).dockW, 230, "the terminals keep 360 each");
  assert.equal(dockTreeLayout({ avail: 800, cols: 2 }).dockW, F.tree);
  assert.deepEqual(dockTreeLayout({ avail: 739, cols: 2 }), { dockW: F.strip, treeW: F.strip, editorW: 0, treeFolded: true, full: false }, "200 would leave the terminals under 270");
  assert.deepEqual(dockTreeLayout({ avail: 739, cols: 2, treeOpen: true }), { dockW: F.tree, treeW: F.tree, editorW: 0, treeFolded: false, full: false }, "opened from the strip: the user asked");
  for (let avail = 0; avail < 2000; avail += 13) for (const cols of [1, 2]) assert.equal(dockTreeLayout({ avail, cols }).full, false);
  assert.doesNotThrow(() => dockTreeLayout());
});

test("omitted shares are the same as null shares", () => {
  assert.deepEqual(dockLayout({ avail: 1190, cols: 1 }), dockLayout({ avail: 1190, cols: 1, dockShare: null, treeShare: null }));
});

test("two panes at 1030: the editor floor comes before the terminals, so the dock is 436 and the terminals 297", () => {
  const r = dockLayout({ avail: 1030, cols: 2, dockShare: null, treeShare: null });
  assert.deepEqual(r, { dockW: 436, treeW: F.strip, editorW: 400, treeFolded: true, full: false });
  assert.equal((1030 - r.dockW) / 2, 297, "two terminals of 297, above the 270 floor");
});

test("the founder's window, 1280 x 900 with two panes and the sidebar open (983 px for the panes and the dock): the explorer folds, it is not Full", () => {
  const r = dockLayout({ avail: 983, cols: 2, dockShare: null, treeShare: null });
  assert.deepEqual(r, { dockW: 436, treeW: F.strip, editorW: 400, treeFolded: true, full: false });
  assert.equal((983 - r.dockW) / 2, 273.5, "two terminals of 273.5, above the 270 floor");
});

test("two panes at 850: the floors cannot be met, so full mode", () => {
  assert.equal(dockLayout({ avail: 850, cols: 2, dockShare: null, treeShare: null }).full, true);
});

test("a wide dock share is held back so the terminal keeps its comfort width", () => {
  const r = dockLayout({ avail: 1500, cols: 1, dockShare: 0.9, treeShare: null });
  assert.equal(r.dockW, 1140, "min(1350, 1500 - 360)");
  assert.equal(1500 - r.dockW, F.termComfy);
  assert.equal(r.full, false);
});

test("resize 1190 -> 850 -> 1190 (two panes) has no memory: the first answer comes back", () => {
  const at = (avail) => dockLayout({ avail, cols: 2, dockShare: null, treeShare: null });
  const first = at(1190);
  assert.deepEqual(first, { dockW: 470, treeW: F.strip, editorW: 434, treeFolded: true, full: false });
  assert.equal((1190 - first.dockW) / 2, F.termComfy, "terminals 360 each");
  assert.equal(at(850).full, true);
  assert.deepEqual(at(1190), first);
});

test("boundary, one pane: the dock stops shrinking at 436 and the terminal gives in only after that", () => {
  // 796 - 360 = 436: the dock is exactly editor floor + strip, the terminal exactly comfortable.
  assert.deepEqual(dockLayout({ avail: 796, cols: 1 }), { dockW: 436, treeW: F.strip, editorW: 400, treeFolded: true, full: false });
  // One px less: the dock holds at 436 and the terminal takes the px (359), instead of the dock growing back.
  const r = dockLayout({ avail: 795, cols: 1 });
  assert.deepEqual(r, { dockW: 436, treeW: F.strip, editorW: 400, treeFolded: true, full: false });
  assert.equal(795 - r.dockW, 359);
});

test("boundary, two panes: full exactly when the dock cannot reach 436 with 270 terminals", () => {
  // 976 - 2*270 = 436
  assert.deepEqual(dockLayout({ avail: 976, cols: 2 }), { dockW: 436, treeW: F.strip, editorW: 400, treeFolded: true, full: false });
  assert.equal(dockLayout({ avail: 975, cols: 2 }).full, true);
});

test("a stored share that would make the dock too small is raised to editor floor + strip when space allows", () => {
  const r = dockLayout({ avail: 1190, cols: 1, dockShare: 0.1, treeShare: null });
  assert.deepEqual(r, { dockW: MIN_DOCK, treeW: F.strip, editorW: F.editor, treeFolded: true, full: false });
});

test("a tree share too big for the editor floor is clamped, and the explorer stays open", () => {
  const r = dockLayout({ avail: 1190, cols: 1, dockShare: 0.62, treeShare: 0.6, explorer: "open" });
  assert.deepEqual(r, { dockW: 738, treeW: 333, editorW: F.editor, treeFolded: false, full: false });
});

test("a tree share under the explorer minimum is raised to it on a wide screen, not folded", () => {
  const r = dockLayout({ avail: 1190, cols: 1, dockShare: 0.62, treeShare: 0.2, explorer: "open" }); // 148 px wanted
  assert.deepEqual(r, { dockW: 738, treeW: F.tree, editorW: 533, treeFolded: false, full: false });
});

test("an explorer opened by hand folds only when the dock is under 605 (tree min + split + editor floor)", () => {
  const unfoldAt = F.tree + F.split + F.editor;
  assert.equal(unfoldAt, 605);
  // cols 1: dockShare picks the dock width directly (the terminal stays comfortable at avail 1500).
  const at = (dockW) => dockLayout({ avail: 1500, cols: 1, dockShare: dockW / 1500, treeShare: 0.05, explorer: "open" });
  assert.deepEqual(at(604), { dockW: 604, treeW: F.strip, editorW: 568, treeFolded: true, full: false });
  assert.deepEqual(at(605), { dockW: 605, treeW: F.tree, editorW: F.editor, treeFolded: false, full: false });
});

test("a wide window keeps the explorer open and gives the editor the rest", () => {
  assert.deepEqual(dockLayout({ avail: 2000, cols: 1, dockShare: 0.62 }), { dockW: 1240, treeW: 248, editorW: 987, treeFolded: false, full: false });
});

test("full mode reports no dock, so a caller cannot size a panel from it by mistake", () => {
  assert.deepEqual(dockLayout({ avail: 700, cols: 2 }), { dockW: 0, treeW: 0, editorW: 0, treeFolded: false, full: true });
});

test("bad input never throws: no usable width is full mode, a bad cols is one column", () => {
  for (const avail of [NaN, undefined, null, -5, 0, Infinity, "1190"]) {
    assert.equal(dockLayout({ avail, cols: 1 }).full, true, String(avail));
  }
  assert.deepEqual(dockLayout({ avail: 1190, cols: 0 }), dockLayout({ avail: 1190, cols: 1 }));
  assert.deepEqual(dockLayout({ avail: 1190, cols: NaN }), dockLayout({ avail: 1190, cols: 1 }));
  assert.deepEqual(dockLayout({ avail: 1190, cols: 1, dockShare: NaN, treeShare: "x" }), dockLayout({ avail: 1190, cols: 1 }));
  assert.doesNotThrow(() => dockLayout());
  assert.equal(dockLayout().full, true);
});

test("dockLayout does not change its argument", () => {
  const args = Object.freeze({ avail: 1190, cols: 2, dockShare: 0.5, treeShare: 0.4 });
  assert.doesNotThrow(() => dockLayout(args));
});

test("treeOpen: the explorer column opened from the strip pushes the terminals down to their floor first", () => {
  // 1190/2 would fold at a 470 dock; opening it asks for 605, which leaves the terminals about 292 each.
  assert.deepEqual(dockLayout({ avail: 1190, cols: 2, treeOpen: true }), {
    dockW: 605, treeW: F.tree, editorW: 400, treeFolded: false, full: false,
  });
  // 1030/2: the terminals are already near their floor, so the column takes what is left of them.
  assert.deepEqual(dockLayout({ avail: 1030, cols: 2, treeOpen: true }), {
    dockW: 490, treeW: F.tree, editorW: 285, treeFolded: false, full: false,
  });
  // One pane, narrow: 816 - 270 = 546.
  assert.deepEqual(dockLayout({ avail: 816, cols: 1, treeOpen: true }), {
    dockW: 546, treeW: F.tree, editorW: 341, treeFolded: false, full: false,
  });
});

test("treeOpen: an editor under 260 beside the open column is full mode", () => {
  // 976/2 has a 436 dock and 540 for the terminals: the column would leave the editor 231.
  assert.equal(dockLayout({ avail: 976, cols: 2 }).full, false);
  assert.equal(dockLayout({ avail: 976, cols: 2, treeOpen: true }).full, true);
  assert.equal(dockLayout({ avail: 1004, cols: 2, treeOpen: true }).full, true, "editor 259");
  assert.deepEqual(dockLayout({ avail: 1005, cols: 2, treeOpen: true }), {
    dockW: 465, treeW: F.tree, editorW: 260, treeFolded: false, full: false,
  });
});

test("treeOpen: an explorer that folded to give the editor its 80 columns opens inside the dock, and the terminals do not move", () => {
  assert.deepEqual(dockLayout({ avail: 1143, cols: 1, treeOpen: true }), { dockW: 693, treeW: 248, editorW: 440, treeFolded: false, full: false });
  assert.equal(dockLayout({ avail: 1623, cols: 1, explorer: "folded", treeOpen: true }).treeW, 248);
});

test("treeOpen changes nothing when the explorer is not folded, or when nothing fits", () => {
  for (const args of [{ avail: 1623, cols: 1 }, { avail: 2000, cols: 1 }, { avail: 1500, cols: 1, dockShare: 0.9 }, { avail: 2400, cols: 2 }]) {
    const plain = dockLayout(args);
    assert.equal(plain.treeFolded, false, JSON.stringify(args));
    assert.deepEqual(dockLayout({ ...args, treeOpen: true }), plain, JSON.stringify(args));
  }
  assert.deepEqual(dockLayout({ avail: 850, cols: 2, treeOpen: true }), dockLayout({ avail: 850, cols: 2 }));
});

test("treeOpen is on only for the boolean true", () => {
  for (const treeOpen of [undefined, null, false, 0, 1, "true", {}]) {
    assert.deepEqual(dockLayout({ avail: 1190, cols: 2, treeOpen }), dockLayout({ avail: 1190, cols: 2 }), String(treeOpen));
  }
});

test("a fractional width is floored first, so every size stays whole pixels", () => {
  assert.deepEqual(dockLayout({ avail: 1190.5, cols: 2 }), dockLayout({ avail: 1190, cols: 2 }));
  assert.deepEqual(dockLayout({ avail: 1190.9, cols: 1 }), dockLayout({ avail: 1190, cols: 1 }));
  const r = dockLayout({ avail: 1190.5, cols: 2 });
  assert.ok(Number.isInteger(r.dockW) && Number.isInteger(r.treeW) && Number.isInteger(r.editorW));
  assert.equal(dockLayout({ avail: 975.9, cols: 2 }).full, true, "975.9 is 975, which is full");
});

test("narrowing the window never grows the dock, and the dock moves by at most 1px per px", () => {
  for (const cols of [1, 2]) {
    for (const dockShare of [null, 0.1, 0.3, 0.5, 0.62, 0.8, 0.9, 1]) {
      let prev = null; // dockW at avail + 1
      for (let avail = 3200; avail >= 300; avail--) {
        const r = dockLayout({ avail, cols, dockShare, treeShare: null });
        const ctx = JSON.stringify({ avail, cols, dockShare, r });
        if (r.full) { prev = null; continue; }
        if (prev !== null) {
          assert.ok(r.dockW <= prev, "dock grew while the window narrowed: " + ctx);
          assert.ok(prev - r.dockW <= 1, "dock jumped: " + ctx);
        }
        prev = r.dockW;
      }
    }
  }
});

test("full mode is one threshold, and stays full below it", () => {
  for (const cols of [1, 2]) {
    const lowest = cols * F.termFloor + MIN_DOCK;
    for (let avail = 0; avail < 3200; avail++) {
      assert.equal(dockLayout({ avail, cols }).full, avail < lowest, JSON.stringify({ avail, cols }));
    }
  }
});

test("invariants hold across widths, column counts and stored shares", () => {
  const shares = [null, 0.1, 0.3, 0.62, 0.9, 1.5];
  const trees = [null, 0.05, 0.15, 0.35, 0.75, 1.2];
  const unfoldAt = F.tree + F.split + F.editor;
  let seen = 0;
  for (let avail = 300; avail <= 3200; avail += 7) {
    for (const cols of [1, 2]) {
      for (const dockShare of shares) {
        for (const treeShare of trees) {
          for (const explorer of [null, "open", "folded"]) {
          const r = dockLayout({ avail, cols, dockShare, treeShare, explorer });
          const ctx = JSON.stringify({ avail, cols, dockShare, treeShare, explorer, r });
          // Full exactly when the smallest dock cannot be had with the terminals at their hard floor.
          assert.equal(r.full, avail - cols * F.termFloor < MIN_DOCK, ctx);
          if (r.full) continue;
          seen++;
          const term = (avail - r.dockW) / cols;
          assert.ok(term >= F.termFloor, "terminals keep their hard floor: " + ctx);
          assert.ok(r.editorW >= F.editor, "editor keeps its floor: " + ctx);
          assert.ok(r.dockW >= MIN_DOCK, ctx);
          assert.ok(Number.isInteger(r.dockW) && Number.isInteger(r.treeW) && Number.isInteger(r.editorW), ctx);
          assert.equal(r.dockW, r.treeW + (r.treeFolded ? 0 : F.split) + r.editorW, "the parts add up to the dock: " + ctx);
          // By itself the explorer is open exactly when the editor has its 80 columns beside it; by hand, when it fits at all.
          assert.equal(r.treeFolded, explorer === "folded" || r.dockW < (explorer === "open" ? unfoldAt : F.tree + F.split + DOCK_EDITOR_WANT), ctx);
          if (explorer === null && !r.treeFolded) assert.ok(r.editorW >= DOCK_EDITOR_WANT, ctx);
          if (r.treeFolded) assert.equal(r.treeW, F.strip, ctx);
          else assert.ok(r.treeW >= F.tree, "an open explorer keeps its minimum: " + ctx);
          // The terminals go below comfort only once the dock is at its smallest.
          if (term < F.termComfy) assert.equal(r.dockW, MIN_DOCK, "squeezed while the dock could still shrink: " + ctx);
          }
        }
      }
    }
  }
  assert.ok(seen > 1000, "the sweep must reach the non-full cases");
});

// --- Full mode: the dock is the whole pane area ---------------------------------------------------------------

test("full mode: the explorer takes its default share up to the 300 px cap while the editor keeps 80 columns, and the editor the rest", () => {
  // 35% of 1100 is 385; mockup B5 shows an explorer of about 260 in Full mode, so the default is capped at 300.
  assert.equal(DOCK_FULL_TREE_MAX, 300);
  assert.deepEqual(dockFullLayout({ width: 1100 }), { treeW: 300, editorW: 795, treeFolded: false });
  assert.equal(dockFullLayout({ width: 1440 }).treeW, 300, "1440 wide, a forced-Full pane area: still 300 (it was 486)");
  assert.equal(dockFullLayout({ width: 2400 }).treeW, 300);
  assert.deepEqual(dockFullLayout({ width: 900 }), { treeW: 238, editorW: 657, treeFolded: false });
});

test("full mode: under 862 it folds by itself, opened by hand it stays down to 605, and folded by hand it stays folded (#483)", () => {
  assert.equal(dockFullLayout({ width: 862 }).treeW, F.tree);
  assert.deepEqual(dockFullLayout({ width: 861 }), { treeW: F.strip, editorW: 825, treeFolded: true });
  assert.equal(dockFullLayout({ width: 800, explorer: "open" }).treeW, 280);
  assert.equal(dockFullLayout({ width: 605, explorer: "open" }).treeW, F.tree, "the explorer minimum still holds (212 wanted)");
  assert.deepEqual(dockFullLayout({ width: 604, explorer: "open" }), { treeW: F.strip, editorW: 568, treeFolded: true });
  assert.deepEqual(dockFullLayout({ width: 1440, explorer: "folded" }), { treeW: F.strip, editorW: 1404, treeFolded: true });
  assert.equal(dockFullLayout({ width: 1440, explorer: "folded", treeOpen: true }).treeW, 300);
});

test("full mode: a share the user dragged is theirs, the cap is only the default's (the splitter can widen it)", () => {
  const at = (treeShare) => dockFullLayout({ width: 1100, treeShare, explorer: "open" }).treeW;
  assert.deepEqual([at(0.5), at(0.4), at(0.15), at(0.25), at(0.05)], [550, 440, 200, 275, F.tree]);
  assert.equal(at(0.75), 1100 - F.split - F.editor, "what leaves the editor its floor");
  assert.equal(dockFullLayout({ width: 1100, treeShare: 0.5 }).treeW, 438, "a share stored before, and nothing chosen: the editor keeps its 80 columns");
});

test("full mode: omitted, null and junk shares are the default share", () => {
  const dflt = dockFullLayout({ width: 1100, treeShare: null });
  assert.deepEqual(dockFullLayout({ width: 1100 }), dflt);
  assert.deepEqual(dockFullLayout({ width: 1100, treeShare: "wide" }), dflt);
  assert.deepEqual(dockFullLayout({ width: 1100, treeShare: NaN }), dflt);
});

test("full mode: a click on the strip opens the explorer at its minimum, however short the editor is left", () => {
  assert.deepEqual(dockFullLayout({ width: 500, treeOpen: true }), { treeW: F.tree, editorW: 500 - F.tree - F.split, treeFolded: false });
  assert.equal(dockFullLayout({ width: 100, treeOpen: true }).editorW, 0, "never negative");
  assert.equal(dockFullLayout({ width: 1100, treeOpen: true }).treeW, 300, "it changes nothing when the explorer is not folded");
});

test("full mode: the parts add up to the width, in whole pixels", () => {
  for (let width = 380; width <= 3200; width += 11) {
    for (const treeShare of [null, 0.15, 0.5, 0.75]) {
      for (const treeOpen of [false, true]) {
        const r = dockFullLayout({ width, treeShare, treeOpen });
        const ctx = JSON.stringify({ width, treeShare, treeOpen, r });
        assert.ok(Number.isInteger(r.treeW) && Number.isInteger(r.editorW), ctx);
        assert.equal(r.treeW + (r.treeFolded ? 0 : F.split) + r.editorW, width, ctx);
      }
    }
  }
});

test("full mode with no width or a junk one is a folded, empty dock", () => {
  for (const width of [undefined, null, NaN, -5, "800"]) {
    const r = dockFullLayout({ width });
    assert.equal(r.treeFolded, true, String(width));
    assert.equal(r.editorW, 0, String(width));
  }
  assert.equal(dockFullLayout().treeFolded, true);
});
