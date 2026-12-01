"use strict";

// The CPU and memory line on each desktop session row (#130, Part C), with the memory-cap warning and the OOM line
// under it. It polls GET /api/resources every 30 s while the browser tab is visible, and once at once when the tab
// comes back (each request renews the server's slow lease, so nothing is sampled while nobody looks); the phone
// fetches nothing (its cards draw no line). What each line says is healthmodel.js's (resLineModel, capLine, oomLine);
// this file builds the elements, every server string as text. app.js's paintCompactRow appends resRowEls(s) after the
// sub-line, and rowLocal carries resRowSig(id), so a row is rebuilt when what it says changes, not on every answer.
//
// The line is a button: the process panel (C7) opens from it. Until then a click does nothing (resLineClick).

const RES_POLL_MS = 30000;

let resTimer = null;
let resLatest = null; // the last GET /api/resources answer; null before the first or after a failed one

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

// resRowSig(id): the row signature's part for this line: its text, title, warning and OOM line, never the time.
function resRowSig(id) {
  const m = resModelFor(id);
  return m ? JSON.stringify([m.line.text, m.line.title, m.cap, m.oom ? m.oom.text : null, m.oom ? m.oom.isNew : null]) : "";
}

// resLineClick: the line was pressed. The process panel (C7) hooks in here.
function resLineClick(_id, _btn) {}

// resWarn: a warning under the line (the cap or the OOM line): the triangle and the text.
function resWarn(cls, text) {
  const d = document.createElement("div");
  d.className = cls;
  d.setAttribute("role", "status");
  const t = document.createElement("span");
  t.textContent = text;
  d.append(uiIcon("triangle-alert", { size: 12 }), t);
  return d;
}

// resRowEls(s): the line, then the cap warning and the OOM line when the box has them. None for an exited session,
// a nested shell (it runs where its parent does, whose row shows the numbers), or a session the answer does not know.
function resRowEls(s) {
  if (!s || s.exited) return [];
  if (typeof isNestedShell === "function" && isNestedShell(s, lastSessions)) return [];
  const m = resModelFor(s.id);
  if (!m) return [];
  const b = document.createElement("button");
  b.setAttribute("type", "button");
  b.className = "hl-res";
  b.setAttribute("aria-expanded", "false");
  b.setAttribute("aria-label", m.line.aria);
  b.title = m.line.title;
  const t = document.createElement("span");
  t.className = "hl-res-t";
  t.textContent = m.line.text;
  const tile = document.createElement("span");
  tile.className = "hl-pchip";
  tile.setAttribute("aria-hidden", "true");
  tile.appendChild(uiIcon("activity", { size: 12 }));
  b.append(t, tile);
  b.onclick = () => resLineClick(s.id, b);
  const out = [b];
  if (m.cap) out.push(resWarn("hl-cap", m.cap));
  if (m.oom) out.push(resWarn("hl-cap hl-oom" + (m.oom.isNew ? " is-new" : ""), m.oom.text));
  return out;
}

function resTick() {
  if (document.hidden) return;
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
  api("/api/resources").then((r) => { resLatest = r; })
    .catch(() => { resLatest = null; }); // no stale numbers; the system banner tells about a lost server
}

// resStart: once, from app start-up. A second call is a no-op. The rows pick an answer up on the list's next repaint.
function resStart() {
  if (resTimer !== null) return;
  resTick();
  resTimer = setInterval(resTick, RES_POLL_MS);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) resTick(); });
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { resStart, resRowSig, resRowEls };
}
