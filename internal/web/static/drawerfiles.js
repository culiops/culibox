"use strict";

// The Files dock's pure decisions (spec 5.4): when a change of dock state leaves
// the files it shows, the discard ask, the Go to file query and the agent-changed
// marks. (The per-session tab memory is docktabs.js's.) No DOM; filesdrawer.js
// wires them. Classic script: browser globals, required under node.
// (The viewer's buttons are the shared toolbar's: viewertoolbar.js.)

// drawerTreeBlocked: should the tree column say "can't be browsed" instead of
// showing a tree? Yes when the drawer names a session whose workspace is known
// and is one /api/fs/list refuses (rootable = filetree.js's rootableCwd, the
// S1 rule): the tree would otherwise still show some other place, under a
// header naming this session. No cwd is not this case (drawerTreeWaits); no session, no block.
function drawerTreeBlocked(sid, cwd, rootable) {
  return !!sid && !!cwd && !rootable;
}

// drawerTreeWaits: must the tree column wait? Yes while the dock names a session whose folder nobody can say yet: its tab has
// none and the session list does not name it (a session just started, a list that has not arrived). The tree would show
// another place meanwhile (#480). A session that is listed without a folder has nothing to wait for: drawerPaint says that
// its folder is not known.
function drawerTreeWaits(sid, cwd, listed) {
  return !!sid && !cwd && !listed;
}

// drawerGoneStep: what the open dock does once a session list arrives, for the
// session it shows. `sessions` is that list (null: a failed poll, which decides
// nothing), `focusedSid` the session the focused pane shows (null: none), and
// `unsaved` whether a dock tab holds an edit. While the list names the session
// the dock is left alone ("keep"), an ended one whose row is kept included: its
// files and changes are still there to review. Once the list no longer names it
// (End session, or its kept row expired) the dock goes the way the session's
// pane went: "follow" when the focused pane shows another listed session (the
// follow asks about an edit itself), else "close", which is also what a reload
// shows. An unsaved edit "hold"s the dock instead of closing: a poll never asks
// and never throws an edit away.
function drawerGoneStep(state, sessions, focusedSid, unsaved) {
  if (!state || !state.open || !state.sessionId || !Array.isArray(sessions)) return "keep";
  const listed = (id) => sessions.some((s) => !!s && s.id === id);
  if (listed(state.sessionId)) return "keep";
  if (focusedSid && focusedSid !== state.sessionId && listed(focusedSid)) return "follow";
  return unsaved ? "hold" : "close";
}

// drawerLeavesFile: does going from `prev` to `next` drawer state take the
// Files view away from the session it was showing? (Closing, switching to
// Access, or moving to another session.) That is when a dirty buffer must ask.
function drawerLeavesFile(prev, next) {
  if (!prev || prev.open !== "files") return false;
  if (!next || next.open !== "files") return true;
  return next.sessionId !== prev.sessionId;
}

// discardAsk: the askConfirm options for throwing away a dirty drawer buffer.
function discardAsk(name) {
  return {
    title: "Discard unsaved changes to " + name + "?",
    body: "Your edits have not been saved.",
    confirmLabel: "Discard",
    danger: true,
  };
}

// goToFileURL: the Files drawer's "Go to file…" query. The existing bounded,
// indexed filename search (no new endpoint, and not a search inside files);
// prefer=<tree root> lists that subtree's matches first.
function goToFileURL(q, root) {
  let u = "/api/fs/search?limit=40&q=" + encodeURIComponent(q);
  if (root) u += "&prefer=" + encodeURIComponent(root);
  return u;
}

// hitsUnderRoot: the hits whose path lies inside `root`. The search also
// returns matches elsewhere under $HOME (the preferred subtree only comes
// first), but the drawer's tree shows one root, so a jump must stay in it.
// Compared on a path boundary: root /home/u/a does not own /home/u/ab/x. No
// root, no hits.
function hitsUnderRoot(hits, root) {
  if (!Array.isArray(hits) || !root) return [];
  const prefix = String(root).replace(/\/+$/, "") + "/";
  return hits.filter((h) => !!h && typeof h.path === "string" && h.path.startsWith(prefix) && h.path.length > prefix.length);
}

// goWantsResolve: should Go to file also ask the server's resolver (POST /api/fs/resolve) about this query? Yes for a
// pasted relative path or file name: no whitespace, and a `/` or a dot-extension holding a letter (so `v0.17.0` is not
// one), with an optional `:line[:col]` after it.
function goWantsResolve(q) {
  if (typeof q !== "string" || !q || /\s/.test(q)) return false;
  if (q.includes("/")) return true;
  const m = /\.([A-Za-z0-9]{1,8})(?::\d+(?::\d+)?)?$/.exec(q);
  return !!m && /[A-Za-z]/.test(m[1]);
}

// goSplitLine: `name:line[:col]` as typed or pasted -> the token the resolver is asked about and where to reveal.
function goSplitLine(q) {
  const m = /^(.+?):(\d+)(?::(\d+))?$/.exec(q);
  if (!m) return { token: q, line: undefined, col: undefined };
  return { token: m[1], line: Number(m[2]), col: m[3] === undefined ? undefined : Number(m[3]) };
}

const GO_EXACT_HEADING = "Exact matches";

// goRows: the Go to file list's rows. `cands` are the resolver's candidates (all kept: outside the tree root and in other
// checkouts too, each naming its worktree), listed first under a heading row (not an option: `heading`, no `path`); then
// the fuzzy `hits` under `root` (hitsUnderRoot) that are not already shown. A candidate with `elsewhere` (the answer's flag,
// stamped on by the caller) was found only in another checkout: `from` is that worktree's name, "" for the main one, the
// same mapping a terminal link click uses (vpCandOpts, viewerpath.js). `at` = {line, col} of a typed `name:line:col`.
function goRows(cands, hits, root, at) {
  const rows = [];
  const shown = new Set();
  // viewerpath.js is loaded before this file in the page; the require is the node tests' path.
  const candOpts = typeof vpCandOpts === "function" ? vpCandOpts : require("./viewerpath.js").vpCandOpts;
  const exact = (Array.isArray(cands) ? cands : []).filter((c) => !!c && typeof c.path === "string" && c.path);
  if (exact.length) rows.push({ heading: true, label: GO_EXACT_HEADING });
  for (const c of exact) {
    const rel = typeof c.rel === "string" && c.rel ? c.rel : c.path;
    const cut = rel.lastIndexOf("/");
    const wt = typeof c.worktree === "string" ? c.worktree : "";
    const where = wt || (c.elsewhere ? "main checkout" : ""); // §6: a copy from another checkout names it
    const row = { exact: true, label: cut >= 0 ? rel.slice(cut + 1) : rel, hint: rel + (where ? " \u00b7 " + where : ""), path: c.path };
    row.line = at ? at.line : undefined;
    row.col = at ? at.col : undefined;
    Object.assign(row, candOpts(c, !!c.elsewhere));
    rows.push(row);
    shown.add(c.path);
  }
  const prefix = String(root || "").replace(/\/+$/, "") + "/";
  for (const h of hitsUnderRoot(hits, root)) {
    if (shown.has(h.path)) continue;
    const rel = h.path.slice(prefix.length);
    const cut = rel.lastIndexOf("/");
    rows.push({ label: cut >= 0 ? rel.slice(cut + 1) : rel, hint: cut >= 0 ? rel.slice(0, cut) : "", path: h.path });
  }
  return rows;
}

// goStep: the row index an arrow key moves to from `active` (-1: none), skipping heading rows and wrapping; -1 when no
// row is an option. delta is 1 (down) or -1 (up).
function goStep(rows, active, delta) {
  const n = Array.isArray(rows) ? rows.length : 0;
  let i = active < 0 ? (delta > 0 ? -1 : n) : active;
  for (let k = 0; k < n; k++) {
    i = (i + delta + n) % n;
    if (rows[i] && !rows[i].heading) return i;
  }
  return -1;
}

// changedSet: the paths to mark with the agent-changed dot in the tree under
// `root`. `files` is the activity reply's [{path, add, del}] (absolute paths as
// the agent wrote them). The set holds each changed file and every folder
// between it and the root, so a collapsed folder shows the dot too; the root
// itself is never in it, and a path outside the root (or relative, or equal to
// the root) is ignored. Paths are normalized (no `.`, `..`, doubled or
// trailing slashes) and compared by segment, so /w2/x does not belong to /w.
function changedSet(files, root) {
  const out = new Set();
  const base = changedSegs(root);
  if (!base || !Array.isArray(files)) return out;
  for (const f of files) {
    const segs = f && typeof f.path === "string" ? changedSegs(f.path) : null;
    if (!segs || segs.length <= base.length) continue;
    if (!base.every((seg, i) => segs[i] === seg)) continue;
    for (let n = base.length + 1; n <= segs.length; n++) out.add("/" + segs.slice(0, n).join("/"));
  }
  return out;
}

// dotsSessionFor: whose changed files the tree marks. The desktop dock's session while it shows Files; else, on a phone, the
// session the Files screen was opened for (or the terminal it follows), which is null once a root is picked by hand; else
// none. Pure: filesdrawer.js passes in what it reads.
function dotsSessionFor(o) {
  const { drawerOwns, drawerSid, mobile, mobileSid } = o || {};
  if (drawerOwns) return drawerSid || null;
  if (mobile) return mobileSid || null;
  return null;
}

// changedSegs: the segments of an absolute path, normalized; null for anything
// else (not a string, relative, empty) and for a path that climbs above "/".
function changedSegs(p) {
  if (typeof p !== "string" || p.charAt(0) !== "/") return null;
  const out = [];
  for (const part of p.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") { if (!out.length) return null; out.pop(); continue; }
    out.push(part);
  }
  return out;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { drawerLeavesFile, drawerGoneStep, discardAsk, drawerTreeBlocked, drawerTreeWaits, goToFileURL, hitsUnderRoot, goWantsResolve, goSplitLine, goRows, goStep, changedSet, changedSegs, dotsSessionFor };
}
