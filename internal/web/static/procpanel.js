"use strict";

// The process panel (#130, Part C): a session's live process list in a non-modal panel beside the sidebar, opened
// from the CPU and memory line on its row (resline.js calls procPanelOpen / procPanelClose from the line's click).
// One panel at a time, desktop only. It asks GET /api/sessions/<id>/procs at once and then every 5 s while it is open
// and the tab is visible; each request renews the server's fast lease and the session's watch, so nothing is listed
// while nobody looks. Esc, the ×, a press outside it or the same line again closes it, and the keyboard goes back to
// the line. It closes by itself when the session leaves the list, ends, or the server no longer knows it, and when
// the window narrows to the phone layout. What it says is healthmodel.js's (procRowsModel, procPanelHeadModel); every
// server string goes in as text.

const PP_POLL_MS = 5000;
const PP_NOTE = "Refreshes every 5 s while open. Names are what each process calls itself, not proof of what ran.";
const PP_COLS = ["Name", "PID", "State", "Mem", "CPU", "Age"];

let ppId = null; // the session whose panel is open; null when none is
let ppEl = null; // its #hl-pop
let ppList = null; // the newest answer shown; null before the first
let ppRowTop = 8; // the top of the line's row when last seen (a row that left keeps the panel where it was)
let ppTimer = null; // the one pending poll
let ppSent = 0; // requests sent, numbered from 1
let ppApplied = 0; // the number of the newest request whose answer was applied

function ppMake(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// ppOpener: the line button of the open panel's session as the list shows it now (a repaint may have rebuilt it).
function ppOpener() {
  const ul = document.getElementById("sessions");
  if (!ul || ppId === null) return null;
  return Array.from(ul.querySelectorAll(".hl-res")).find((b) => b.dataset.sid === ppId) || null;
}

function ppSession(id) {
  return (typeof lastSessions !== "undefined" && Array.isArray(lastSessions) ? lastSessions : []).find((s) => s && s.id === id) || null;
}

function procPanelIsOpen(id) {
  return ppId !== null && ppId === id;
}

// ppShut: remove the panel and stop its poll. focusBack: the keyboard goes to the line (when it is still listed).
function ppShut(focusBack) {
  if (ppId === null) return;
  const opener = ppOpener();
  if (ppTimer !== null) clearTimeout(ppTimer);
  ppTimer = null;
  if (ppEl) ppEl.remove();
  ppEl = null;
  ppId = null;
  ppList = null;
  if (opener) {
    opener.setAttribute("aria-expanded", "false");
    if (focusBack) opener.focus();
  }
}

// procPanelClose: Esc, the × or the line again: closed, and the keyboard back on the line.
function procPanelClose() {
  ppShut(true);
}

// ppFocusInside: the keyboard is in the panel, so closing it for another reason must not leave it nowhere.
const ppFocusInside = () => !!(ppEl && document.activeElement && ppEl.contains(document.activeElement));

// ppPlace: the left edge on the sidebar's right edge (never past the window's right edge), the top level with the row
// and inside the window.
function ppPlace() {
  if (!ppEl) return;
  const side = document.getElementById("sidebar");
  const sr = side ? side.getBoundingClientRect() : { right: 0 };
  const opener = ppOpener();
  let row = opener;
  while (row && !(row.classList && row.classList.contains("srow"))) row = row.parentElement;
  if (row) ppRowTop = row.getBoundingClientRect().top;
  const left = Math.round(sr.right + 6);
  const top = ppRowTop - 8;
  const h = ppEl.getBoundingClientRect().height || 0;
  ppEl.style.left = left + "px";
  ppEl.style.maxWidth = Math.max(0, window.innerWidth - left - 8) + "px";
  ppEl.style.top = Math.round(Math.max(8, Math.min(top, window.innerHeight - h - 8))) + "px";
}

// ppRow: one process, every cell as text.
function ppRow(r) {
  const tr = ppMake("tr", r.isD ? "is-d" : "");
  const name = ppMake("td", "hl-dn");
  name.title = r.name;
  if (r.tree) {
    const t = ppMake("span", "hl-tr", r.tree);
    t.style.paddingLeft = r.indent + "px";
    name.appendChild(t);
  }
  name.appendChild(document.createTextNode(r.name));
  const st = ppMake("td", "hl-dst", r.state);
  if (r.stateTitle) st.title = r.stateTitle;
  const mem = ppMake("td", "", r.mem);
  if (r.memTitle) mem.title = r.memTitle;
  const cpu = ppMake("td", "", r.cpu);
  if (r.cpuTitle) cpu.title = r.cpuTitle;
  tr.append(name, ppMake("td", "hl-dpid", r.pid), st, mem, cpu, ppMake("td", "hl-dage", r.age));
  return tr;
}

// ppPaint: the newest answer (or "measuring…" before the first) into the open panel: title, sub, cap warning, rows.
function ppPaint() {
  if (!ppEl) return;
  const head = procPanelHeadModel(ppList);
  ppEl.querySelector(".hl-pop-t").textContent = head.title;
  const sub = ppEl.querySelector(".hl-pop-sub");
  sub.textContent = head.sub;
  sub.title = head.subTitle;
  // The cap warning is the row's own (resline.js's answer, every 30 s), repeated here for a box at its cap.
  const m = typeof resModelFor === "function" ? resModelFor(ppId) : null;
  let cap = ppEl.querySelector(".hl-dcap");
  if (m && m.cap) {
    if (!cap) {
      cap = ppMake("div", "hl-dcap");
      cap.setAttribute("role", "status");
      cap.append(uiIcon("triangle-alert", { size: 12 }), ppMake("span"));
      ppEl.insertBefore(cap, ppEl.querySelector(".hl-dwrap"));
    }
    cap.children[1].textContent = m.cap;
  } else if (cap) {
    cap.remove();
  }
  const body = ppEl.querySelector("tbody");
  if (head.msg) {
    const tr = ppMake("tr");
    const td = ppMake("td", "hl-dmsg", head.msg);
    td.setAttribute("colspan", String(PP_COLS.length));
    tr.appendChild(td);
    body.replaceChildren(tr);
  } else {
    body.replaceChildren(...procRowsModel(ppList).map(ppRow));
  }
  ppPlace();
}

// ppBuild: the panel's frame (head, the table's wrapper, the note), for session s.
function ppBuild(s) {
  const pop = ppMake("div");
  pop.id = "hl-pop";
  pop.setAttribute("role", "dialog");
  pop.setAttribute("aria-modal", "false");
  pop.setAttribute("aria-labelledby", "hl-pop-t");
  const head = ppMake("div", "hl-pop-head");
  const ttl = ppMake("div", "hl-pop-ttl");
  const t = ppMake("span", "hl-pop-t");
  t.setAttribute("id", "hl-pop-t");
  ttl.append(ppMake("span", "hl-pop-sess", s.name || s.id), t);
  const x = ppMake("button", "btn btn-ghost btn-icon btn-sm hl-pop-x");
  x.setAttribute("type", "button");
  x.setAttribute("aria-label", "Close (Esc)");
  x.title = "Close (Esc)";
  x.appendChild(uiIcon("x", { size: 14 }));
  x.onclick = () => procPanelClose();
  head.append(ttl, ppMake("span", "hl-pop-sub"), x);
  const wrap = ppMake("div", "hl-dwrap");
  const table = ppMake("table");
  const thead = ppMake("thead");
  const hr = ppMake("tr");
  for (const c of PP_COLS) hr.appendChild(ppMake("th", c === "State" ? "hl-dst" : "", c));
  thead.appendChild(hr);
  table.append(thead, ppMake("tbody"));
  wrap.appendChild(table);
  pop.append(head, wrap, ppMake("p", "hl-pop-note", PP_NOTE));
  return pop;
}

// procPanelOpen(id, opener): the panel for session id, replacing any other. Nothing on the phone.
function procPanelOpen(id, opener) {
  if (typeof mobileActive === "function" && mobileActive(window.innerWidth)) return;
  if (procPanelIsOpen(id)) return;
  const s = ppSession(id);
  if (!s) return;
  ppShut(false);
  ppId = id;
  ppList = null;
  ppEl = ppBuild(s);
  document.body.appendChild(ppEl);
  const line = ppOpener() || opener;
  if (line) line.setAttribute("aria-expanded", "true");
  ppPaint();
  ppEl.querySelector(".hl-pop-x").focus();
  ppTick();
}

// ppPoll(ms): the one pending poll is due in ms; null stops it.
function ppPoll(ms) {
  if (ppTimer !== null) clearTimeout(ppTimer);
  ppTimer = ms === null ? null : setTimeout(ppTick, ms);
}

function ppTick() {
  if (ppId === null) return ppPoll(null);
  const s = ppSession(ppId);
  if (!s || s.exited || (typeof mobileActive === "function" && mobileActive(window.innerWidth))) {
    ppShut(ppFocusInside());
    return;
  }
  if (document.hidden) return ppPoll(null); // started again by the tab coming back
  ppPoll(PP_POLL_MS);
  const id = ppId;
  const n = ++ppSent;
  const late = () => ppId !== id || n < ppApplied;
  api("/api/sessions/" + encodeURIComponent(id) + "/procs").then((l) => {
    if (late()) return;
    ppApplied = n;
    ppList = l;
    ppPaint();
  }).catch((e) => {
    if (late()) return;
    ppApplied = n;
    if (e && e.status === 404) {
      ppShut(ppFocusInside()); // the server no longer knows the session
      return;
    }
    ppList = { procs: [], unavailable: (e && e.message) || "no answer" }; // never the old rows
    ppPaint();
  });
}

// ppEscOwned: an Esc pressed in the panel, on the sidebar or on the page itself closes the panel; one in the terminal,
// the dock or an editor is theirs.
function ppEscOwned(t) {
  if (!t || t === document.body || t === document.documentElement) return true;
  const side = document.getElementById("sidebar");
  return !!((ppEl && ppEl.contains(t)) || (side && side.contains(t)));
}

if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
  document.addEventListener("keydown", (e) => {
    if (ppId === null || e.key !== "Escape" || e.defaultPrevented || !ppEscOwned(e.target)) return;
    e.preventDefault(); // used: a maximised dock (app.js) stays as it is
    procPanelClose();
  });
  // Capture: the press is seen before whatever it lands on acts. The line itself is not "outside": its click toggles.
  document.addEventListener("pointerdown", (e) => {
    if (ppId === null || !ppEl || ppEl.contains(e.target)) return;
    const opener = ppOpener();
    if (opener && opener.contains(e.target)) return;
    ppShut(ppFocusInside());
  }, true);
  document.addEventListener("visibilitychange", () => {
    if (ppId !== null) ppTick();
  });
  if (typeof mobileMediaQuery === "function" && typeof window !== "undefined" && window.matchMedia) {
    window.matchMedia(mobileMediaQuery()).addEventListener("change", () => {
      if (ppId !== null) ppTick();
    });
  }
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { procPanelOpen, procPanelClose, procPanelIsOpen };
}
