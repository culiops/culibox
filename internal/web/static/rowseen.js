"use strict";

// What this browser has looked at (the unread mark on session rows) and the age of a row's state.
// Stored per browser, so an upgrade marks nothing: a session seen for the first time counts as looked at.

const SEEN_KEY = "agent-box:seen"; // {v:1, s:{<sid>: {t: <state_since or "">, u: <bool>}}}
const SEEN_ARIA = ", finished, not looked at yet";

let seenMem = null; // used once the storage has thrown: the marks then last for this page load
// Marked unread by hand while on screen: kept until the session has left the screen once, is opened again, or has a new turn.
let seenHeld = new Set();

function seenAttention(s) {
  return (typeof attentionClass === "function" ? attentionClass : require("./attention.js").attentionClass)(s);
}

// seenParse: anything that is not the stored shape reads as empty.
function seenParse(raw) {
  const out = Object.create(null);
  try {
    const v = JSON.parse(raw);
    if (!v || v.v !== 1 || !v.s || typeof v.s !== "object" || Array.isArray(v.s)) return out;
    for (const id of Object.keys(v.s)) {
      const r = v.s[id];
      if (r && typeof r.t === "string" && typeof r.u === "boolean") out[id] = { t: r.t, u: r.u };
    }
  } catch (_) { /* not JSON */ }
  return out;
}

// seenLoad reads the storage every time: another tab may have written since.
function seenLoad() {
  if (seenMem === null) {
    try { return seenParse(globalThis.localStorage.getItem(SEEN_KEY)); } catch (_) { seenMem = "{}"; }
  }
  return seenParse(seenMem);
}

function seenSave(rec) {
  const raw = JSON.stringify({ v: 1, s: rec });
  if (seenMem === null) {
    try { globalThis.localStorage.setItem(SEEN_KEY, raw); return; } catch (_) { /* kept below */ }
  }
  seenMem = raw;
}

// seenTime: the session's state_since, "" when it is missing or not a time.
function seenTime(since) {
  return typeof since === "string" && !Number.isNaN(Date.parse(since)) ? since : "";
}

// seenStep: the next records and held set. rec is {sid: {t, u}}; looked and held are sets of sids.
// sessions is a fresh list, or null when only what is on screen changed (a focus, a pane): then nothing is
// marked or dropped, because this page's list may be older than what another tab has stored.
function seenStep(rec, sessions, looked, held) {
  const next = Object.create(null);
  const newTurn = new Set();
  if (!sessions) {
    for (const id of Object.keys(rec)) next[id] = { t: rec[id].t, u: rec[id].u };
  } else {
    for (const s of sessions) {
      if (!s || !s.id) continue;
      const t = seenTime(s.state_since);
      const old = rec[s.id];
      const r = old ? { t: old.t, u: old.u } : { t, u: false };
      // Only a LATER time is a new finish, so an older answer never brings a cleared mark back.
      if (old && t && seenAttention(s) === "done" && (!r.t || Date.parse(t) > Date.parse(r.t))) { r.u = true; r.t = t; newTurn.add(s.id); }
      if (s.activity === "working") { r.u = false; newTurn.add(s.id); }
      next[s.id] = r;
    }
  }
  const stillHeld = new Set();
  for (const id of held) if (looked.has(id) && !newTurn.has(id)) stillHeld.add(id);
  for (const id of looked) if (next[id] && !stillHeld.has(id)) next[id].u = false;
  const ids = Object.keys(next);
  const changed = ids.length !== Object.keys(rec).length ||
    ids.some((id) => !rec[id] || rec[id].t !== next[id].t || rec[id].u !== next[id].u);
  return { rec: next, held: stillHeld, changed };
}

// seenRun: one step over the stored records; written only when something changed.
function seenRun(sessions, looked) {
  const step = seenStep(seenLoad(), sessions, looked, seenHeld);
  seenHeld = step.held;
  if (step.changed) seenSave(step.rec);
}

// seenUnread: finished its turn since this browser looked. Blocked on you, and working, win over the mark.
function seenUnread(s) {
  if (!s || seenAttention(s) !== "done") return false;
  const r = seenLoad()[s.id];
  return !!(r && r.u);
}

// seenCanMark: the row menu offers "Mark as unread".
function seenCanMark(s) {
  return !!s && seenAttention(s) === "done" && !seenUnread(s);
}

function seenMark(s, onScreen) {
  const rec = seenLoad();
  rec[s.id] = { t: seenTime(s.state_since) || (rec[s.id] ? rec[s.id].t : ""), u: true };
  seenSave(rec);
  if (onScreen) seenHeld.add(s.id);
}

// seenRelease: the person opened the session (a row, the palette, a notification), so a look counts again.
function seenRelease(id) {
  seenHeld.delete(id);
}

// seenTook: session `id` goes on as `to` (sessionseat.js). The mark goes with it; a start is no finish, so the time is the new one's.
function seenTook(id, to, s) {
  const held = seenHeld.delete(id);
  if (held && to) seenHeld.add(to);
  const rec = seenLoad();
  if (!rec[id]) return;
  if (to && !rec[to]) rec[to] = { t: seenTime(s && s.state_since), u: rec[id].u };
  delete rec[id];
  seenSave(rec);
}

// ageText: how long the state has lasted. A time in the future (the two clocks differ) reads "now".
function ageText(since, nowMs) {
  const at = Date.parse(seenTime(since));
  if (Number.isNaN(at)) return "";
  const min = Math.floor((nowMs - at) / 60000);
  if (min < 1) return "now";
  if (min < 60) return min + "m";
  if (min < 1440) return Math.floor(min / 60) + "h";
  return Math.floor(min / 1440) + "d";
}

// rowSeenWrap: the name's place on a desktop row. The box is one line high and wraps (kit.css), so the age drops out
// of it as a whole before the name is cut. The dot is always built and shown by the row's .is-unread.
function rowSeenWrap(nm) {
  const box = document.createElement("span");
  box.className = "nmbox";
  const lead = document.createElement("span");
  lead.className = "nmlead";
  const dot = document.createElement("i");
  dot.className = "newdot";
  dot.setAttribute("aria-hidden", "true");
  lead.append(nm, dot);
  const ago = document.createElement("span");
  ago.className = "ago";
  box.append(lead, ago);
  return box;
}

// rowSeenPaint writes the mark and the age into a built row, without rebuilding it (a rebuild drops focus and hover,
// and one made by the window's focus event would eat the click that brought the window back).
function rowSeenPaint(li, s, nowMs) {
  const ago = li.querySelector(".ago");
  if (!ago) return; // a phone, nested or ending row
  const age = ageText(s.state_since, nowMs);
  if (ago.textContent !== age) ago.textContent = age;
  const title = age ? "In this state since " + new Date(s.state_since).toLocaleString() : "";
  if (ago.title !== title) ago.title = title;
  const unread = seenUnread(s);
  li.classList.toggle("is-unread", unread);
  const nm = li.querySelector(".nm"); // absent while it is being renamed
  if (!nm) return;
  if (unread) nm.setAttribute("aria-label", nm.textContent + SEEN_ARIA);
  else if (nm.getAttribute("aria-label") !== null) nm.removeAttribute("aria-label");
}

function paintRowsSeen(ul, sessions, nowMs) {
  if (!ul) return;
  const byId = new Map((sessions || []).map((s) => [s.id, s]));
  for (const li of ul.children) {
    const s = li.dataset && byId.get(li.dataset.sid);
    if (s) rowSeenPaint(li, s, nowMs);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { SEEN_KEY, SEEN_ARIA, seenStep, seenRun, seenUnread, seenCanMark, seenMark, seenRelease, seenTook, ageText, rowSeenWrap, rowSeenPaint, paintRowsSeen };
}
