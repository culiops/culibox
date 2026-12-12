"use strict";

// Settings › Health (#256, #130): the CuliBox, Host, Disks and Storage cards. What each line says is healthmodel.js's (pure);
// this file builds the DOM, every server string as text (createElement / textContent, never markup), and runs the
// page's poll: GET /api/health every 5 s while the tab is shown and the browser tab is visible (each request renews
// the server's lease, so nothing is sampled while nobody looks). shell.js calls loadHealth when the tab is shown and
// healthLeave when it is left or Settings closes.

const HEALTH_POLL_MS = 5000;
const HL_DISKS_NOTE = "Low means under 10 % free (at least 5 GB, at most 20 GB). Every CuliBox page then shows a banner.";
const HL_PRUNE_CMD = "culibox box setup -prune-local";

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

function hlStorageCard(storage, nowMs) {
  const m = storageModel(storage, nowMs);
  const card = hlCard("hl-t-store", "Storage", m.when);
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
  return card;
}

// renderHealth(root, data, nowMs): the cards for one GET /api/health answer ({snapshot, paths}) into root.
function renderHealth(root, data, nowMs) {
  const snap = (data && data.snapshot) || {};
  const paths = (data && data.paths) || {};
  // The count on the Library nav item follows the same answer as the Library row, so the tab and the chip never disagree.
  const lib = data && data.library;
  if (lib && typeof libuSetCount === "function") libuSetCount({ on: lib.on, offers: lib.offers });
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
