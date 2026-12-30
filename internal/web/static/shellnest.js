"use strict";

// Companion-shell nesting: a shell started from a session carries that
// session's id as parent_id and is listed under it, not as a row of its own.
// Pure decisions, no DOM. Classic script: the three names below are browser
// globals used by mobileshell.js and deskshell.js (so this loads before both);
// under node they are required.
//
// A shell is nested only when its parent is in the list AND the parent is not
// itself a shell. The second rule keeps a hand-made parent chain or cycle from
// hiding sessions: only top-level rows are ever walked for children, so a
// nested row whose parent is also nested would never be listed at all.
//
// A third rule: the row with the parent's id must be the parent. A later
// session that got a freed number must never adopt the shell or end it with
// itself. The link names the parent's seat (sessionseat.js), which a parent that
// was started again still has, so it may well be newer than its shell (#495). A
// link without a seat (made by an older CuliBox) has only the times to go by:
// the parent must not be newer; a missing `created` on either side does not
// block nesting.

function shellParentOf(s, sessions) {
  if (!s || !s.parent_id) return null;
  for (const p of sessions || []) {
    if (p && p.id === s.parent_id) return p.parent_id || !shellLinked(s, p) ? null : p;
  }
  return null;
}

// shellLinked: `p`, the row with the number shell `s` names as its parent, is that parent.
function shellLinked(s, p) {
  if (s.parent_seat && p.seat) return p.seat === s.parent_seat;
  return !(Date.parse(p.created) > Date.parse(s.created));
}

// shellChildren: Map<parentId, shells[]>, each list oldest first (ties and
// missing `created` keep list order). Only shells whose parent is present count.
function shellChildren(sessions) {
  const out = new Map();
  const list = sessions || [];
  const when = (s) => { const t = Date.parse(s.created); return Number.isNaN(t) ? Infinity : t; };
  list.forEach((s, i) => {
    if (!shellParentOf(s, list)) return;
    if (!out.has(s.parent_id)) out.set(s.parent_id, []);
    out.get(s.parent_id).push({ s, i, t: when(s) });
  });
  for (const [k, v] of out) {
    v.sort((a, b) => (a.t === b.t ? a.i - b.i : a.t < b.t ? -1 : 1));
    out.set(k, v.map((x) => x.s));
  }
  return out;
}

// isNestedShell: listed under a parent that is present in `sessions`.
function isNestedShell(s, sessions) {
  return shellParentOf(s, sessions) !== null;
}

// shellLabel: "shell N", N being the 1-based place among its parent's shells by
// creation time; the session's own name when it is not nested.
function shellLabel(s, sessions) {
  if (!isNestedShell(s, sessions)) return s ? s.name : "";
  // By id, not identity: a caller may hold a copy of the row's session.
  const idx = shellChildren(sessions).get(s.parent_id).findIndex((c) => c.id === s.id);
  return "shell " + (idx + 1);
}

// liveShellsOf: the parent's nested shells that have not exited, oldest first.
// "detached" still counts: the process is alive, only no client is attached.
function liveShellsOf(parentId, sessions) {
  return (shellChildren(sessions).get(parentId) || []).filter((s) => s.status !== "exited");
}

// headerShells: what a pane header's shell button is about (#482), for the session `pid` the pane shows. `placeOf(id)` says
// where a shell is on the page now: "hidden" (nowhere on screen), or the words for where it is seen ("on screen", "own pane").
//
//   shells  the session's running shells, {id, label, place}, oldest first; `label` is the sidebar's ("shell 1")
//   off     the ids of those that are hidden
//
// With one in `off` the header says "Shells N" (N = shells.length) and brings them back; with none it is "+ Shell", as it
// always was: either there is no shell to come back to, or every one is on screen already. A shell that ended, or that
// a reboot stopped, does not count: there is nothing running to show.
function headerShells(pid, sessions, placeOf) {
  const runs = typeof shellRuns === "function" ? shellRuns : require("./shelldock.js").shellRuns;
  const live = pid ? liveShellsOf(pid, sessions).filter(runs) : [];
  const shells = live.map((s) => ({ id: s.id, label: shellLabel(s, sessions), place: placeOf(s.id) }));
  return { shells, off: shells.filter((x) => x.place === "hidden").map((x) => x.id) };
}

// killDialogOpts: the question confirmKill asks. With no live shells it is the
// plain End dialog, word for word what shipped before nesting; with n > 0 it
// adds the second way out ("End session only" leaves the shells as top-level
// rows, the parent being gone).
//
// `more` is optional: { notHome, profile, phone } (#424). phone: false when a desktop asks this short question (a shell has no agent to
// name), so the link says where a desktop goes. A clone session with work not home (`notHome` is its not-home line) adds the
// not-home note and a link to its home (notHomeAskLink); leaving `more` out, or an empty line, gives today's object word for word.
function killDialogOpts(name, id, n, more) {
  const label = name || id;
  const opts = !(n > 0)
    ? {
      title: "End session",
      body: 'End session "' + label + '"? This cannot be undone.',
      confirmLabel: "End",
      danger: true,
    }
    : {
      title: "End session",
      body: 'End "' + label + '" and its ' + n + (n === 1 ? " shell" : " shells") + "? This cannot be undone.",
      confirmLabel: "End all",
      altLabel: "End session only",
      danger: true,
    };
  const notHome = (more && more.notHome) || "";
  if (notHome) {
    opts.notes = [notHomeNote(notHome)];
    const link = notHomeAskLink(more.profile, more.phone !== false);
    if (link) opts.tail = [link];
  }
  return opts;
}

// shellList: "shell 1", "shell 1 and shell 2", "shell 1, shell 2 and shell 3".
function shellList(names) {
  if (names.length < 2) return names.join("");
  return names.slice(0, -1).join(", ") + " and " + names[names.length - 1];
}

// shellMidTrunc: `s` cut to `max` characters with ONE ellipsis in the middle (the first half, "…", the last half: 12 and 11 for
// 24), so both ends of a name stay readable; a string of `max` or fewer is returned whole. Counts characters, not UTF-16 units.
function shellMidTrunc(s, max) {
  const text = s == null ? "" : String(s);
  const chars = Array.from(text);
  if (chars.length <= max) return text;
  const keep = Math.max(max - 1, 0), head = Math.ceil(keep / 2), tail = keep - head;
  return chars.slice(0, head).join("") + "\u2026" + chars.slice(chars.length - tail).join("");
}

// The longest session name the alt button spells out; a longer one is middle-truncated (see killDialogDeskOpts).
const KILL_ALT_NAME_MAX = 24;

// notHomeNote: the End dialogs' last note for a clone with work not home (`line` is the not-home line, never ""). One
// text for End session (killDialogDeskOpts) and the stopped banner's End all (stoppedbanner.js).
function notHomeNote(line) {
  return "Not home yet: " + line + ". It stays in the private copy until it comes home.";
}

// notHomeAskLink: the link an ask dialog carries to the home of work not home (#424): the Came home page, or on a phone the project's
// Branches. who: the session's name, when the dialog has more than one link. It is safetyhome.js's button, which closes the ask with
// "cancel" (it ends nothing) and then opens the home. In the page safetyHomeLink is a global; node tests get it from the module.
// Also the stopped banner's End all (stoppedbanner.js). null when safetyhome.js did not load (no global, and no `require` in a browser):
// the dialog then has its note and no link, never a throw.
function notHomeAskLink(profile, phone, who) {
  const mk = typeof safetyHomeLink === "function" ? safetyHomeLink : typeof module !== "undefined" && module.exports ? require("./safetyhome.js").safetyHomeLink : null;
  if (!mk) return null;
  const label = phone ? "Open " + (who ? who + " " : "") + "Branches" : "Open Came home" + (who ? " for " + who : "");
  return mk(label, "nothome", { profile }, { inAsk: true, title: "Close this question and open " + (phone ? "the project's Branches" : "the Came home page") });
}

// killDialogDeskOpts: the desktop End session dialog (frame M5.2): what ends, what
// is left alone, and the second way out named for what it keeps. shellNames are
// the live shells' labels ("shell 1"); cwd is the workspace as the page shows it
// ("~/…"), "" when the session has none, which drops the Files note rather than
// leaving a sentence about nothing. Both answers mean what killIdsFor says:
// confirm ends the parent and its shells, alt the parent only. One shell is the
// frame's "End both"; two or more keep today's "End all", since "both" would not
// be true. The phone keeps killDialogOpts. `more` is optional: { exited, notHome, profile }. An exited session's body says it
// already stopped (the agent is not about to stop), and a clone session's not-home line is the last note; leaving `more`
// out gives the live-session options, word for word.
function killDialogDeskOpts(name, id, shellNames, cwd, more) {
  const label = name || id;
  const names = shellNames || [];
  const n = names.length;
  const exited = !!(more && more.exited);
  const notHome = (more && more.notHome) || "";
  const notes = [];
  if (cwd) notes.push(["Files in its workspace, ", { mono: cwd }, ", are not touched."]);
  const opts = {
    title: "End session " + label + "?",
    body: exited
      ? label + " has already stopped. Ending it removes it from the sidebar, and it can't be restarted after that."
      : "The agent stops now and " + label + " leaves the sidebar. An ended session can't be restarted.",
    notes,
    confirmLabel: "End session",
    danger: true,
    cls: "end",
  };
  const homeNote = notHome ? [notHomeNote(notHome)] : null;
  const homeLink = homeNote ? notHomeAskLink(more.profile, false) : null;
  if (homeLink) opts.tail = [homeLink];
  if (!(n > 0)) {
    if (homeNote) notes.push(homeNote);
    return opts;
  }
  const only = "\u201cEnd " + label + " only\u201d";
  notes.push(["It has " + n + (n === 1 ? " shell" : " shells") + " open, " + shellList(names) + ". " + only +
    " keeps " + (n === 1 ? "that shell running as its own row." : "those shells running as their own rows.")]);
  if (homeNote) notes.push(homeNote);
  opts.confirmLabel = n === 1 ? "End both" : "End all";
  // The footer is one row in a 480px card: a long name must not push " only" off the button (the CSS ellipsis would end it at
  // "End payments-platform-sre-produc…", which next to "End both" no longer says it ends the session alone). The NAME is
  // middle-truncated so the button always ends in " only"; its tooltip is the whole label, and the title, body and notes above
  // keep the full name. The CSS ellipsis stays as the last resort for a narrower card.
  opts.altLabel = "End " + shellMidTrunc(label, KILL_ALT_NAME_MAX) + " only";
  opts.altTitle = "End " + label + " only";
  return opts;
}

// endNeedsAsk: whether End must ask on the desktop. Only something at stake asks: a session still running, a live shell
// that would end with it, or clone work not home yet (`notHome` is the not-home line, "" for none). A session the list no
// longer holds asks, since nothing is known about it.
function endNeedsAsk(session, liveShells, notHome) {
  return !session || !session.exited || liveShells > 0 || notHome !== "";
}

// killIdsFor: which sessions to end for the user's answer, parent first.
function killIdsFor(outcome, parentId, shells) {
  if (outcome === "confirm") return [parentId, ...(shells || []).map((s) => s.id)];
  if (outcome === "alt") return [parentId];
  return [];
}

// shellEndList: names joined as an English list for the End-both toast: "a", "a and b", "a, b and c".
function shellEndList(labels) {
  const l = (labels || []).map(String);
  return l.length < 2 ? l.join("") : l.slice(0, -1).join(", ") + " and " + l[l.length - 1];
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { notHomeAskLink, shellEndList, shellChildren, isNestedShell, shellLabel, liveShellsOf, headerShells, killDialogOpts, notHomeNote, killDialogDeskOpts, endNeedsAsk, killIdsFor, shellMidTrunc, shellLinked };
}
