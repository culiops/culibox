"use strict";

// Settings › Health (#256, #130). The phone has the CuliBox, Host, Disks and Storage cards; the desktop has what needs you on top,
// then the rows Memory, CPU, CuliBox, Disks, Storage and a closed Details fold (renderHealthDesk). What each line says is
// healthmodel.js's (pure); this file builds the DOM, every server string as text (createElement / textContent, never markup), and runs the
// page's poll: GET /api/health every 5 s while the tab is shown and the browser tab is visible (each request renews
// the server's lease, so nothing is sampled while nobody looks). shell.js calls loadHealth when the tab is shown and
// healthLeave when it is left or Settings closes.

const HEALTH_POLL_MS = 5000;
const HL_DISKS_NOTE = "Low means under 10 % free (at least 5 GB, at most 20 GB). Every CuliBox page then shows a banner.";
const HL_PRUNE_CMD = "culibox box setup -prune-local";
const HL_FREE_DOC = "docs/INSTALL.md#free-disk-space";

let healthTimer = null;
let healthGen = 0; // bumped by healthLeave: an answer from an earlier poll paints nothing
let healthPainted = false;

function hlEl(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

// hlCard: a section titled `title` with `when` right-aligned in its head.
function hlCard(id, title, when) {
  const sec = hlEl("section", "hl-card");
  sec.setAttribute("aria-labelledby", id);
  const head = hlEl("div", "hl-head");
  const h = hlEl("h2", "hl-title", title);
  h.setAttribute("id", id);
  head.append(h, hlEl("span", "hl-when", when));
  sec.appendChild(head);
  return sec;
}

const HL_LEVEL_CHIP = { low: "chip chip-needs", critical: "chip chip-error" };
const HL_LEVEL_METER = { low: "meter is-low", critical: "meter is-crit" };

// hlDiskRow: one diskRowsModel row. A same-disk row shows only its sub; an unavailable one its reason; the others
// the line, a chip when low or critical, and the used meter.
function hlDiskRow(r) {
  const row = hlEl("div", "hl-row" + (HL_LEVEL_CHIP[r.level] ? " is-" + r.level : ""));
  const k = hlEl("div", "hl-k", r.label);
  if (r.path) {
    const p = hlEl("div", "hl-sub mono", r.path);
    p.setAttribute("title", r.path);
    k.appendChild(p);
  }
  const v = hlEl("div", "hl-v");
  if (r.sub) {
    v.appendChild(hlEl("span", "hl-sub", r.sub));
  } else {
    const line = hlEl("div", "hl-line", r.line);
    if (HL_LEVEL_CHIP[r.level]) {
      line.appendChild(document.createTextNode(" "));
      line.appendChild(hlEl("span", HL_LEVEL_CHIP[r.level], r.level));
    }
    v.appendChild(line);
    if (r.pct !== null) v.appendChild(hlMeter(HL_LEVEL_METER[r.level] || "meter", r.pct, r.pct + " % used"));
  }
  row.append(k, v);
  return row;
}

// hlMeter: the used meter, `pct` wide, with its label for a screen reader.
function hlMeter(cls, pct, label) {
  const m = hlEl("div", cls);
  m.setAttribute("role", "img");
  m.setAttribute("aria-label", label);
  const fill = hlEl("i");
  fill.style.width = pct + "%";
  m.appendChild(fill);
  return m;
}

// hlRow: a label | value row. `sub` is the muted line under the label, `vsub` the one under the value, `vtail` a
// muted part on the value's own line; `pct` (when a number) draws the meter labelled `meter`.
function hlRow(r) {
  const k = hlEl("div", "hl-k", r.k);
  if (r.sub) k.appendChild(hlEl("div", "hl-sub", r.sub));
  const v = hlEl("div", "hl-v", r.v);
  if (r.vtail) v.appendChild(hlEl("span", "hl-sub", r.vtail));
  if (typeof r.pct === "number") v.appendChild(hlMeter("meter", r.pct, r.meter));
  if (r.link) {
    // A button that goes elsewhere in Settings: r.link = {text, run}, inline after the value (the phone hides it, phone.css).
    const b = hlEl("button", "link hl-lib-link", r.link.text);
    b.setAttribute("type", "button");
    b.onclick = r.link.run;
    v.append(document.createTextNode(" "), b);
  }
  if (r.vsub) v.appendChild(hlEl("div", "hl-sub", r.vsub));
  const row = hlEl("div", "hl-row");
  row.append(k, v);
  return row;
}

// hlLibraryRow: the one Library row (1c, libuHealthRow: W33-W35) with its Open Library link, or null with no library answer (/api/health
// `library`), no added skill to check, or a page without libraryupdates.js.
function hlLibraryRow(library) {
  const r = typeof libuHealthRow === "function" ? libuHealthRow(library) : null;
  if (!r) return null;
  const go = () => { if (typeof selectSettingsTab === "function") selectSettingsTab("library"); };
  return { k: r.k, v: r.v, link: { text: r.link, run: go } };
}

// hlCuliboxCard: the CuliBox server and everything it runs (culiboxModel), and on macOS the box VM (vmLine), then the Library row. `library`
// is optional.
function hlCuliboxCard(snapshot, nowMs, library) {
  const m = culiboxModel(snapshot, nowMs);
  const card = hlCard("hl-t-cb", "CuliBox", m.when);
  for (const r of m.rows) card.appendChild(hlRow(r));
  const vm = vmLine(snapshot && snapshot.vm);
  if (vm) card.appendChild(hlRow(vm));
  const lib = hlLibraryRow(library);
  if (lib) card.appendChild(hlRow(lib));
  if (m.rows.length) card.appendChild(hlEl("p", "hl-note", m.note));
  return card;
}

// hlHostCard: the machine's memory, CPU and load (hostModel).
function hlHostCard(host, nowMs) {
  const m = hostModel(host, nowMs);
  const card = hlCard("hl-t-host", "Host", m.when);
  for (const r of m.rows) card.appendChild(hlRow(r));
  return card;
}

function hlDisksCard(snapshot, paths, nowMs) {
  const disks = (snapshot && snapshot.disks) || [];
  // The disks are read together; the first one's time is the card's.
  const when = disks.length ? "checked " + hlAgo(disks[0].at, nowMs) : "measuring…";
  const card = hlCard("hl-t-disks", "Disks", when);
  for (const r of diskRowsModel(snapshot, paths)) card.appendChild(hlDiskRow(r));
  card.appendChild(hlEl("p", "hl-note", HL_DISKS_NOTE));
  return card;
}

// hlCell: a category | size cell; `note` (the clone count, "may share layers") follows the label and `muted`
// (reclaimable, unreadable, mounts) the size, both grey.
function hlCell(c) {
  const cell = hlEl("div", "hl-cell");
  const label = hlEl("span", "", c.label);
  if (c.note) label.append(document.createTextNode(" "), hlEl("span", "muted", c.note));
  const val = hlEl("span", "", c.value);
  if (c.muted) val.appendChild(hlEl("span", "muted", c.muted));
  cell.append(label, val);
  return cell;
}

function hlGrid(cells) {
  const g = hlEl("div", "hl-grid");
  for (const c of cells) g.appendChild(hlCell(c));
  return g;
}

function hlSubhead(text, sub) {
  const h = hlEl("div", "hl-subhead", text);
  if (sub) {
    h.appendChild(document.createTextNode(" "));
    h.appendChild(hlEl("span", "hl-sub", sub));
  }
  return h;
}

// hlStorageNote: the model's note with the prune command set in <code>.
function hlStorageNote(note) {
  const p = hlEl("p", "hl-note");
  const at = note.indexOf(HL_PRUNE_CMD);
  if (at < 0) { p.textContent = note; return p; }
  p.append(document.createTextNode(note.slice(0, at)), hlEl("code", "", HL_PRUNE_CMD),
    document.createTextNode(note.slice(at + HL_PRUNE_CMD.length)));
  return p;
}

// hlStorageBody: the sizes, the Docker block and the note of a storageModel result, into `card`.
function hlStorageBody(card, m) {
  if (m.cells.length) card.appendChild(hlGrid(m.cells));
  const d = m.docker;
  if (d) {
    card.appendChild(hlSubhead(d.heading, d.sub));
    if (d.cells.length) card.appendChild(hlGrid(d.cells));
    if (d.own.length) {
      card.appendChild(hlSubhead("CuliBox's part of it", ""));
      card.appendChild(hlGrid(d.own));
    }
  }
  card.appendChild(hlStorageNote(m.note));
}

function hlStorageCard(storage, nowMs) {
  const m = storageModel(storage, nowMs);
  const card = hlCard("hl-t-store", "Storage", m.when);
  hlStorageBody(card, m);
  return card;
}

// ---------------------------------------------------------------- desktop (UI simplify, slice E, U12)

// hlFreeLink: the docs section on freeing disk space. `key` finds it again after a repaint.
function hlFreeLink(key, button) {
  const a = docsLinkEl("How to free space", HL_FREE_DOC);
  if (button) a.className = "btn btn-sm docs-link";
  a.setAttribute("data-hl-key", "free-" + key);
  return a;
}

function hlProblem(p) {
  const box = hlEl("div", "hl-prob is-" + p.kind);
  if (typeof uiIcon === "function") box.appendChild(uiIcon("hard-drive", { size: 16 }));
  const text = hlEl("div", "hl-v");
  text.appendChild(hlEl("div", "hl-prob-title", p.title));
  for (const line of p.body) text.appendChild(hlEl("div", "hl-sub", line));
  if (p.next) text.appendChild(hlEl("div", "hl-sub", p.next));
  if (p.pct !== null) text.appendChild(hlMeter(HL_LEVEL_METER[p.kind] || "meter", p.pct, p.pct + " % used"));
  box.appendChild(text);
  if (p.action === "free") box.appendChild(hlFreeLink(p.key, true));
  if (p.action === "vm") {
    const b = hlEl("button", "btn btn-sm", "Open VM folders");
    b.setAttribute("type", "button");
    b.setAttribute("data-hl-key", "vm-" + p.key);
    b.onclick = () => { if (typeof selectSettingsTab === "function") selectSettingsTab("vmfolders"); };
    box.appendChild(b);
  }
  return box;
}

// hlDiskItem: one disk inside the Disks row: its name, its path, then free of total with the chip and meter, or why not.
function hlDiskItem(r) {
  const item = hlEl("div", "hl-disk");
  item.appendChild(hlEl("div", "hl-disk-name", r.label));
  if (r.path) {
    const p = hlEl("div", "hl-sub mono", r.path);
    p.setAttribute("title", r.path);
    item.appendChild(p);
  }
  if (r.sub) {
    item.appendChild(hlEl("div", "hl-sub", r.sub));
    return item;
  }
  const line = hlEl("div", "hl-line", r.line);
  if (HL_LEVEL_CHIP[r.level]) line.append(document.createTextNode(" "), hlEl("span", HL_LEVEL_CHIP[r.level], r.level));
  item.appendChild(line);
  if (r.pct !== null) item.appendChild(hlMeter(HL_LEVEL_METER[r.level] || "meter", r.pct, r.pct + " % used"));
  return item;
}

// hlDeskRows: the always-shown rows. Each source's age (or state) is under its own label.
function hlDeskRows(snap, paths, nowMs, library) {
  const list = hlEl("section", "hl-card hl-list");
  list.setAttribute("aria-label", "This machine");
  const add = (spec) => { const r = hlRow(spec); list.appendChild(r); return r; };
  const subs = (...parts) => parts.filter(Boolean).join(" · ");

  const host = hostModel(snap.host, nowMs);
  const hostRow = (name) => host.rows.find((r) => r.k === name) || { k: name, v: "measuring…", sub: "" };
  const mem = hostRow("Memory");
  add(Object.assign({}, mem, { sub: subs(mem.sub, snap.host ? host.when : "") }));
  const cpu = Object.assign({}, hostRow("CPU"));
  const cpuPct = snap.host && hlPresent(snap.host.cpu_percent) ? Math.max(0, Math.min(100, Math.round(Number(snap.host.cpu_percent)))) : null;
  if (cpuPct !== null) Object.assign(cpu, { pct: cpuPct, meter: cpuPct + " % of CPU used" });
  add(cpu);

  const cb = culiboxModel(snap, nowMs);
  const all = cb.rows[1];
  if (!all) add({ k: "CuliBox", v: "measuring…" });
  else {
    const row = add({ k: "CuliBox", sub: cb.when, v: all.v,
      vsub: all.vsub ? "With everything it runs, including the agents of host sessions." : "" });
    if (all.vsub) row.children[1].appendChild(hlEl("div", "hl-sub", all.vsub));
  }
  const vm = vmLine(snap.vm);
  if (vm) add(vm);
  const lib = hlLibraryRow(library);
  if (lib) add(lib).querySelector("button").setAttribute("data-hl-key", "library");

  const disks = (snap.disks) || [];
  const diskRows = diskRowsModel(snap, paths);
  const dr = add({ k: "Disks", sub: disks.length ? "checked " + hlAgo(disks[0].at, nowMs) : "", v: diskRows.length ? "" : "measuring…" });
  for (const r of diskRows) dr.children[1].appendChild(hlDiskItem(r));

  const store = storageModel(snap.storage, nowMs);
  // With no sizes, the state ("measuring…", "could not be measured") is the value itself.
  const sr = add({ k: "Storage", sub: store.cells.length ? store.when : "", v: store.cells.length ? "" : store.when });
  hlStorageBody(sr.children[1], store);
  sr.children[1].appendChild(hlFreeLink("storage", false));
  return list;
}

// hlDetails: what a person cannot act on. Its title says when one of its numbers could not be read.
function hlDetails(snap, nowMs, open) {
  const cb = culiboxModel(snap, nowMs);
  const load = hostModel(snap.host, nowMs).rows.find((r) => r.k === "Load");
  const server = cb.rows[0], children = cb.rows[2];
  const unread = (server && (server.vsub || /not measured|not counted/.test(server.v))) ||
    (children && children.v.startsWith("unavailable")) || (load && load.v === "not measured");
  const d = hlEl("details", "hl-card hl-details");
  d.open = open;
  const sum = hlEl("summary", "hl-head");
  sum.setAttribute("data-hl-key", "details");
  if (typeof uiIcon === "function") sum.appendChild(uiIcon("chevron-right", { size: 14 }));
  sum.append(hlEl("span", "hl-title", "Details"), document.createTextNode(" "),
    hlEl("span", "hl-sub", "server, load, child processes" + (unread ? " · some numbers could not be read" : "")));
  d.appendChild(sum);
  for (const r of [server, children, load]) if (r) d.appendChild(hlRow(r));
  if (server) d.appendChild(hlEl("p", "hl-note", cb.note));
  d.appendChild(hlEl("p", "hl-note", HL_DISKS_NOTE));
  return d;
}

// renderHealthDesk: the desktop page. It is rebuilt every 5 s, so the fold, the keyboard focus and the scroll are carried over.
function renderHealthDesk(root, snap, paths, nowMs, library) {
  const scroller = root.parentElement;
  const top = scroller ? scroller.scrollTop : 0;
  const fold = root.querySelector("details.hl-details");
  const active = document.activeElement;
  const key = active && root.contains(active) ? active.getAttribute("data-hl-key") : null;

  const parts = [];
  const problems = healthProblems(snap, paths);
  if (problems.length) {
    const sec = hlEl("section", "hl-problems");
    sec.setAttribute("aria-label", "Needs you");
    for (const p of problems) sec.appendChild(hlProblem(p));
    parts.push(sec);
  }
  parts.push(hlDeskRows(snap, paths, nowMs, library), hlDetails(snap, nowMs, !!(fold && fold.open)));
  root.replaceChildren(...parts);

  if (key) {
    const again = root.querySelector('[data-hl-key="' + key + '"]');
    if (again) again.focus({ preventScroll: true });
  }
  if (scroller) scroller.scrollTop = top;
}

// renderHealth(root, data, nowMs): one GET /api/health answer ({snapshot, paths}) into root.
function renderHealth(root, data, nowMs) {
  const snap = (data && data.snapshot) || {};
  const paths = (data && data.paths) || {};
  // The count on the Library nav item follows the same answer as the Library row, so the tab and the chip never disagree.
  const lib = data && data.library;
  if (lib && typeof libuSetCount === "function") libuSetCount({ on: lib.on, offers: lib.offers });
  if (typeof drawerDesktop === "function" && drawerDesktop()) {
    renderHealthDesk(root, snap, paths, nowMs, data && data.library);
    return;
  }
  root.replaceChildren(hlCuliboxCard(snap, nowMs, data && data.library), hlHostCard(snap.host, nowMs), hlDisksCard(snap, paths, nowMs),
    hlStorageCard(snap.storage, nowMs));
}

function healthBody() {
  const panel = document.getElementById("health");
  return panel ? panel.querySelector(".hl-body") : null;
}

function healthTick() {
  if (document.hidden) return;
  const gen = healthGen;
  api("/api/health").then((data) => {
    if (gen !== healthGen) return;
    const body = healthBody();
    if (!body) return;
    renderHealth(body, data, Date.now());
    healthPainted = true;
  }).catch((e) => {
    if (gen !== healthGen || healthPainted) return; // a later failure keeps the last numbers
    const body = healthBody();
    if (body) body.replaceChildren(hlEl("p", "hl-note", "unavailable: " + ((e && e.message) || "could not load")));
  });
}

// loadHealth: the tab is shown. Fetch now and every 5 s; a call while the poll runs is a no-op.
function loadHealth() {
  if (healthTimer !== null) return;
  healthTick();
  healthTimer = setInterval(healthTick, HEALTH_POLL_MS);
}

// healthLeave: the tab is left or Settings closed. Stop the poll; an answer still on its way paints nothing.
function healthLeave() {
  if (healthTimer !== null) clearInterval(healthTimer);
  healthTimer = null;
  healthGen++;
  healthPainted = false;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { renderHealth, loadHealth, healthLeave };
}
