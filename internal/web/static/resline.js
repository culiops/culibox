"use strict";

// The CPU and memory line on each desktop session row (#130, Part C), with the memory-cap warning and the OOM line
// under it. It polls GET /api/resources every 30 s while the browser tab is visible (5 s while the server is still
// measuring), and at once when the tab comes back; each request renews the server's slow lease, so nothing is sampled
// while nobody looks. A hidden tab and the phone (its rows draw no line, only the warnings of the session record) stop the poll; coming back, or the window
// crossing into desktop width, starts it again. What each line says is healthmodel.js's (resLineModel, capLine,
// oomLine); this file builds the elements, every server string as text.
//
// A row is rebuilt only when its make-up changes (resRowSig: a line or not, a cap warning or not, an OOM line or not,
// whether it is new, and the texts of the guard and no-network warnings), never for new numbers: reconcile.js replaces a row whose signature moved, and that drops the
// focus inside it (a focused ⋯ or line button) and any open peek. Each answer instead rewrites the numbers of the rows
// already painted, in place (resPaintInPlace). app.js's paintCompactRow appends resRowEls(s) after the sub-line, and
// rowLocal carries resRowSig(id, s).
//
// The line is a button: it opens and closes the session's process panel (procpanel.js), and shows it pressed while open.

const RES_POLL_MS = 30000;
const RES_MEASURING_MS = 5000;
const END_BOX_LABEL = "End this box's sessions…";

let resStarted = false;
let resTimer = null; // the one pending poll; null while stopped (hidden tab, phone)
let resLatest = null; // the newest GET /api/resources answer; null before the first or after a failed one
let resSent = 0; // requests sent, numbered from 1
let resApplied = 0; // the number of the newest request whose answer was applied

// resModelFor: what the row of session `id` shows, or null for none.
function resModelFor(id) {
  const r = resLatest;
  if (!r) return null;
  const u = (r.sessions || []).find((x) => x && x.id === id);
  const line = resLineModel(u, r);
  if (!line) return null;
  const box = u && u.box && !u.unavailable ? (r.boxes || []).find((b) => b && b.name === u.box) : null;
  const top = box ? (r.box_top || []).find((t) => t && t.box === box.name) : null;
  return { line, cap: capLine(box, top), oom: oomLine(box) };
}

// guardWarnText: the line under a row whose box lost a guarded file's read-only mount (Info.guard_dropped, #400), or ""
// for none. The names are file names the server derived; they are only ever put in a string rendered with textContent.
function guardWarnText(files) {
  const f = Array.isArray(files) ? files.map(String).filter(Boolean) : [];
  if (!f.length) return "";
  return f.join(", ") + (f.length > 1 ? " are" : " is") + " no longer read-only in this box";
}

// netWarnText: the line under a row whose box has no network now (Info.box_network, #491), or "". The server's whole sentence,
// with the reason; CuliBox repairs it by itself, so there is nothing to press. Only ever rendered with textContent.
function netWarnText(s) {
  return s && typeof s.box_network === "string" ? s.box_network : "";
}

// boxSessionsOf(s, sessions): the live sessions that share session `s`'s box, as {id, name} (the name falls back to the id), for the
// End this box's sessions… confirm (#425). [] for a session with no box (a Host session, or a server that does not say): there is no
// box to end the sessions of. `sessions` is the page's list (lastSessions).
function boxSessionsOf(s, sessions) {
  const b = s && typeof s.box === "string" ? s.box : "";
  if (!b || !Array.isArray(sessions)) return [];
  return sessions.filter((x) => x && x.box === b && !x.exited).map((x) => ({ id: x.id, name: x.name || x.id }));
}

// endBoxButton(box): the "End this box's sessions…" control of a guard warning (#425), or null without a box name. Pressing it hands the box
// name to the page's endBoxSessions (app.js: one confirm, then the sessions end). The press is the button's own: it never opens the row.
function endBoxButton(box) {
  if (!box || typeof box !== "string") return null;
  const b = document.createElement("button");
  b.setAttribute("type", "button");
  b.className = "btn btn-sm hl-end-box";
  b.textContent = END_BOX_LABEL;
  b.onclick = (e) => {
    if (e && typeof e.stopPropagation === "function") e.stopPropagation();
    if (typeof endBoxSessions === "function") endBoxSessions(box);
  };
  return b;
}

// resRowSig(id, s): the row signature's part for this line: what the row is made of, never its numbers or the time.
// `s` is the session record: a guard warning rides on it, not on the resources poll, so it moves the signature itself.
function resRowSig(id, s) {
  const m = resModelFor(id);
  const g = guardWarnText(s && s.guard_dropped);
  const n = netWarnText(s);
  if (!m && !g && !n) return "";
  const e = g && s && s.box ? 1 : 0; // the End this box's sessions… button (#425)
  return JSON.stringify(m ? ["line", !!m.cap, !!m.oom, !!(m.oom && m.oom.isNew), g, e, n] : ["guard", g, e, n]);
}

// resLineClick: the line was pressed: the session's process panel opens, or closes when it is the one open.
function resLineClick(id, btn) {
  if (typeof procPanelIsOpen !== "function") return;
  if (procPanelIsOpen(id)) procPanelClose();
  else procPanelOpen(id, btn);
}

// resWarn: a warning under the line (`kind` "cap", "oom", "guard" or "net"): the triangle and the text, then `action` (an element) when given.
function resWarn(id, kind, cls, text, action) {
  const d = document.createElement("div");
  d.className = action ? cls + " hl-cap-act" : cls;
  d.setAttribute("role", "status");
  d.dataset.sid = id;
  d.dataset.res = kind;
  const t = document.createElement("span");
  t.textContent = text;
  d.append(uiIcon("triangle-alert", { size: 12 }), t);
  if (action) d.appendChild(action);
  return d;
}

// resSetLine: the line button's numbers (the text, its tooltip and its accessible name).
function resSetLine(b, line) {
  const t = b.querySelector(".hl-res-t");
  if (t && t.textContent !== line.text) t.textContent = line.text;
  if (b.title !== line.title) b.title = line.title;
  if (b.getAttribute("aria-label") !== line.aria) b.setAttribute("aria-label", line.aria);
}

// resRowEls(s, opts): the line, then the guard warning (#400), the no-network warning (#491), the cap warning and the OOM line when the box has them. None for
// an exited session or a nested shell (it runs where its parent does, whose row shows the numbers). A session the answer
// does not know has no line, but those two warnings still show: they come from the session record, not the poll.
// opts.guardOnly (the phone row, which polls nothing): only those two, or none, never the line or the other box warnings.
function resRowEls(s, opts) {
  if (!s || s.exited) return [];
  if (typeof isNestedShell === "function" && isNestedShell(s, lastSessions)) return [];
  const guard = guardWarnText(s.guard_dropped);
  const net = netWarnText(s);
  const fromRecord = () => [
    ...(guard ? [resWarn(s.id, "guard", "hl-cap", guard, endBoxButton(s.box))] : []),
    ...(net ? [resWarn(s.id, "net", "hl-cap", net)] : []),
  ];
  if (opts && opts.guardOnly) return fromRecord();
  const m = resModelFor(s.id);
  if (!m) return fromRecord();
  const b = document.createElement("button");
  b.setAttribute("type", "button");
  b.className = "hl-res";
  b.dataset.sid = s.id;
  b.setAttribute("aria-expanded", typeof procPanelIsOpen === "function" && procPanelIsOpen(s.id) ? "true" : "false");
  const t = document.createElement("span");
  t.className = "hl-res-t";
  const tile = document.createElement("span");
  tile.className = "hl-pchip";
  tile.setAttribute("aria-hidden", "true");
  tile.appendChild(uiIcon("activity", { size: 12 }));
  b.append(t, tile);
  resSetLine(b, m.line);
  b.onclick = () => resLineClick(s.id, b);
  const out = [b, ...fromRecord()];
  if (m.cap) out.push(resWarn(s.id, "cap", "hl-cap", m.cap));
  if (m.oom) out.push(resWarn(s.id, "oom", "hl-cap hl-oom" + (m.oom.isNew ? " is-new" : ""), m.oom.text));
  return out;
}

// resPaintInPlace: the newest numbers into the rows already painted. A part that came or went is left to the
// list's next paint (resRowSig moved, so that row is rebuilt).
function resPaintInPlace() {
  const ul = document.getElementById("sessions");
  if (!ul) return;
  for (const b of Array.from(ul.querySelectorAll(".hl-res"))) {
    const m = resModelFor(b.dataset.sid);
    if (m) resSetLine(b, m.line);
  }
  for (const d of Array.from(ul.querySelectorAll(".hl-cap"))) {
    if (d.dataset.res === "guard" || d.dataset.res === "net") continue; // its text comes from the session record, and a change rebuilds the row (resRowSig)
    const m = resModelFor(d.dataset.sid);
    const text = !m ? null : d.dataset.res === "oom" ? (m.oom ? m.oom.text : null) : m.cap;
    const t = d.querySelector("span");
    if (text !== null && t && t.textContent !== text) t.textContent = text;
  }
}

// resPoll(ms): the one pending poll is due in ms; null stops it.
function resPoll(ms) {
  if (resTimer !== null) clearTimeout(resTimer);
  resTimer = ms === null ? null : setTimeout(resTick, ms);
}

function resTick() {
  if (document.hidden || (typeof mobileActive === "function" && mobileActive(window.innerWidth))) {
    resPoll(null); // started again by the tab coming back or the window crossing into desktop width
    return;
  }
  resPoll(RES_POLL_MS);
  const n = ++resSent;
  api("/api/resources").then((r) => {
    if (n < resApplied) return; // a newer answer is already shown
    resApplied = n;
    resLatest = r;
    resPaintInPlace();
    if (r && r.measuring && n === resSent) resPoll(RES_MEASURING_MS);
  }).catch(() => {
    if (n < resApplied) return;
    resApplied = n;
    resLatest = null; // no stale numbers; the system banner tells about a lost server
  });
}

// resStart: once, from app start-up. A second call is a no-op.
function resStart() {
  if (resStarted) return;
  resStarted = true;
  resTick();
  document.addEventListener("visibilitychange", resTick); // hidden: stops at once; visible: fetches at once
  if (typeof mobileMediaQuery === "function" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", resTick);
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { resStart, resRowSig, resRowEls, boxSessionsOf, endBoxButton };
}
